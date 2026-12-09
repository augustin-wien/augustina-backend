package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	"github.com/augustin-wien/augustina-backend/health"
	"github.com/augustin-wien/augustina-backend/keycloak"
	"github.com/augustin-wien/augustina-backend/mailer"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/augustin-wien/augustina-backend/wordpress"
)

// wordPressHealthIssue is the issue number looked up to test the WordPress API.
// The plugin answers with exists=false, so nothing is created.
const wordPressHealthIssue = "augustina-health-check"

// checkMailServer can be replaced in tests
var checkMailServer = mailer.Check

// getSystemHealth godoc
//
//	@Summary 		Check the connected services
//	@Description	Checks Keycloak (connection, service account roles, roles and groups), the WordPress integration and the mail server, without changing anything or sending mails
//	@Tags			Settings
//	@Produce		json
//	@Success		200 {object} health.Report
//	@Security		KeycloakAuth
//	@Router			/settings/system/health/ [get]
func getSystemHealth(w http.ResponseWriter, r *http.Request) {
	licenseGroups, licenseGroupsErr := database.Db.ListLicenseGroups()
	settings, settingsErr := database.Db.GetSettings()

	report := health.NewReport()
	report.Add(keycloak.KeycloakClient.Health(licenseGroups, licenseGroupsErr))
	report.Add(wordPressHealth(settings, settingsErr, licenseGroups, licenseGroupsErr))
	report.Add(mailServerHealth())

	if report.Status != health.OK {
		log.Info("getSystemHealth: system status is ", report.Status)
	}
	if err := utils.WriteJSON(w, http.StatusOK, report); err != nil {
		log.Error("getSystemHealth: ", err)
	}
}

// wordPressAPIMessage explains a failed request to the WordPress plugin
func wordPressAPIMessage(err error) string {
	var statusErr *wordpress.StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Hint()
	}
	return "WordPress ist nicht erreichbar: " + err.Error()
}

func wordPressHealth(settings *ent.Settings, settingsErr error, licenseGroups []string, licenseGroupsErr error) health.Section {
	s := health.NewSection("wordpress", "WordPress-Integration", "")
	if settingsErr != nil {
		s.Add(health.Check{ID: "config", Title: "Einstellungen", Status: health.Error,
			Message: "Die Einstellungen können nicht aus der Datenbank gelesen werden: " + settingsErr.Error()})
		return s
	}

	inviteURL, apiKey := settings.WordPressInviteURL, settings.WordPressInviteAPIKey
	if inviteURL == "" || apiKey == "" {
		c := health.Check{ID: "config", Title: "Einstellungen", Status: health.OK,
			Message: "Die WordPress-Integration ist nicht eingerichtet (API-URL und API-Schlüssel unter Module)."}
		if len(licenseGroups) > 0 {
			c.Status = health.Warning
			c.Message = "Die WordPress-Integration ist nicht eingerichtet, obwohl es digitale Ausgaben gibt: Käufer*innen erhalten keinen Login-Link zur Onlineausgabe. API-URL und API-Schlüssel unter Module eintragen."
		}
		s.Add(c)
		return s
	}
	if u, err := url.Parse(inviteURL); err == nil {
		s.Summary = u.Scheme + "://" + u.Host + u.Path
	}

	if _, err := wordpress.LookupIssue(inviteURL, apiKey, wordPressHealthIssue); err != nil {
		s.Add(health.Check{ID: "api", Title: "Plugin und API-Schlüssel", Status: health.Error, Message: wordPressAPIMessage(err)})
		return s
	}
	s.Add(health.Check{ID: "api", Title: "Plugin und API-Schlüssel", Status: health.OK,
		Message: "Das augustin-ki-Plugin ist erreichbar und akzeptiert den API-Schlüssel."})

	s.Add(wordPressIssuesCheck(inviteURL, apiKey, licenseGroups, licenseGroupsErr))
	s.Add(onlinePaperCheck(settings.OnlinePaperUrl))
	return s
}

func wordPressIssuesCheck(inviteURL, apiKey string, licenseGroups []string, licenseGroupsErr error) health.Check {
	c := health.Check{ID: "issues", Title: "Ausgaben in WordPress", Status: health.OK}
	if licenseGroupsErr != nil {
		c.Status = health.Error
		c.Message = "Die Lizenzgruppen der Ausgaben können nicht aus der Datenbank gelesen werden: " + licenseGroupsErr.Error()
		return c
	}
	if len(licenseGroups) == 0 {
		c.Message = "Keine Ausgabe hat eine Lizenzgruppe."
		return c
	}
	for _, lg := range licenseGroups {
		if wordpress.IssueNumber(lg) == "" {
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, lg+": kein gültiger Name für WordPress (nur Buchstaben, Ziffern, _ und -, höchstens 32 Zeichen)")
			continue
		}
		issue, err := wordpress.LookupIssue(inviteURL, apiKey, lg)
		switch {
		case err != nil:
			c.Status = health.Error
			c.Details = append(c.Details, lg+": "+wordPressAPIMessage(err))
		case !issue.Exists:
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, lg+": gibt es in WordPress nicht")
		case !issue.Published:
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“ ist nicht veröffentlicht", lg, issue.Title))
		case issue.IsDemo:
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“ (Demo-Ausgabe)", lg, issue.Title))
		default:
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“", lg, issue.Title))
		}
	}
	switch c.Status {
	case health.OK:
		c.Message = "Zu allen Lizenzgruppen gibt es eine veröffentlichte Ausgabe in WordPress."
	case health.Warning:
		c.Message = "Nicht zu allen Lizenzgruppen gibt es eine veröffentlichte Ausgabe in WordPress:"
	default:
		c.Message = "Nicht alle Ausgaben konnten in WordPress nachgeschlagen werden:"
	}
	return c
}

func onlinePaperCheck(onlinePaperURL string) health.Check {
	c := health.Check{ID: "online-paper", Title: "Onlineausgabe", Status: health.OK}
	if onlinePaperURL == "" {
		c.Status = health.Warning
		c.Message = "Es ist keine URL der Onlineausgabe eingetragen; Mails an Käufer*innen enthalten keinen Link dorthin."
		return c
	}
	req, err := http.NewRequest(http.MethodGet, onlinePaperURL, nil)
	if err != nil {
		c.Status = health.Error
		c.Message = "Die URL der Onlineausgabe ist ungültig: " + err.Error()
		return c
	}
	req.Header.Set("User-Agent", "augustina-backend")
	client := http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		c.Status = health.Error
		c.Message = "Die Onlineausgabe ist nicht erreichbar: " + err.Error()
		return c
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		c.Status = health.Error
		c.Message = fmt.Sprintf("Die Onlineausgabe unter %s antwortet mit Status %d.", onlinePaperURL, resp.StatusCode)
		return c
	}
	c.Message = fmt.Sprintf("Die Onlineausgabe unter %s ist erreichbar.", onlinePaperURL)
	return c
}

func mailServerHealth() health.Section {
	cfg := config.Config
	s := health.NewSection("mail", "Mailserver", "")
	if cfg.SMTPServer != "" {
		s.Summary = fmt.Sprintf("%s:%s · Absender %s", cfg.SMTPServer, cfg.SMTPPort, cfg.SMTPSenderAddress)
	}

	c := health.Check{ID: "connection", Title: "Verbindung, Anmeldung und Absender", Status: health.Error}
	res, err := checkMailServer()
	var checkErr *mailer.CheckError
	if errors.As(err, &checkErr) {
		switch checkErr.Step {
		case mailer.CheckStepConfig:
			c.Message = "Der Mailserver ist nicht vollständig eingerichtet. Fehlende Umgebungsvariablen: " + checkErr.Err.Error()
		case mailer.CheckStepConnect:
			c.Message = fmt.Sprintf("Der Mailserver %s ist nicht erreichbar: %v", res.Address, checkErr.Err)
		case mailer.CheckStepTLS:
			c.Message = "Die verschlüsselte Verbindung (STARTTLS) zum Mailserver ist fehlgeschlagen: " + checkErr.Err.Error()
		case mailer.CheckStepAuth:
			c.Message = fmt.Sprintf("Der Mailserver lehnt die Anmeldung als %s ab: %v", cfg.SMTPUsername, checkErr.Err)
		case mailer.CheckStepSender:
			c.Message = fmt.Sprintf("Der Mailserver lehnt den Absender %s ab: %v", cfg.SMTPSenderAddress, checkErr.Err)
		default:
			c.Status = health.Warning
			c.Message = "Der Mailserver akzeptiert Anmeldung und Absender, aber die Verbindung wurde nicht sauber beendet: " + checkErr.Err.Error()
		}
		s.Add(c)
		return s
	}
	if err != nil {
		c.Message = "Der Mailserver kann nicht geprüft werden: " + err.Error()
		s.Add(c)
		return s
	}

	login := "ohne Anmeldung"
	if res.Authenticated {
		login = "mit Anmeldung als " + cfg.SMTPUsername
	}
	c.Status = health.OK
	switch res.Encryption {
	case mailer.EncryptionTLS:
		c.Message = fmt.Sprintf("Der Mailserver %s ist über TLS erreichbar (%s) und akzeptiert den Absender. Es wurde keine Mail gesendet.", res.Address, login)
	case mailer.EncryptionSTARTTLS:
		c.Message = fmt.Sprintf("Der Mailserver %s ist über STARTTLS erreichbar (%s) und akzeptiert den Absender. Es wurde keine Mail gesendet.", res.Address, login)
	default:
		c.Status = health.Warning
		c.Message = fmt.Sprintf("Der Mailserver %s ist erreichbar (%s) und akzeptiert den Absender, aber die Verbindung ist nicht verschlüsselt.", res.Address, login)
	}
	s.Add(c)
	return s
}
