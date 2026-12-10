package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
//	@Description	Checks Keycloak (connection, service account roles, roles and groups), the WordPress integration if its module is on (an invite URL is set) and the mail server, without changing anything or sending mails
//	@Tags			Settings
//	@Produce		json
//	@Success		200 {object} health.Report
//	@Security		KeycloakAuth
//	@Router			/settings/system/health/ [get]
func getSystemHealth(w http.ResponseWriter, r *http.Request) {
	licenseGroups, licenseGroupsErr := database.Db.ListLicenseGroups()
	settings, settingsErr := database.Db.GetSettings()

	report := health.NewReport()
	report.Add(keycloak.KeycloakClient.Health(licenseGroups, licenseGroupsErr, frontendRedirects(settings)...))
	// Without readable settings it is unknown whether the module is on, so the error is shown
	if settingsErr != nil || settings.WordPressInviteURL != "" {
		report.Add(wordPressHealth(settings, settingsErr, licenseGroups, licenseGroupsErr))
	}
	report.Add(mailServerHealth())

	if report.Status != health.OK {
		log.Info("getSystemHealth: system status is ", report.Status)
	}
	if err := utils.WriteJSON(w, http.StatusOK, report); err != nil {
		log.Error("getSystemHealth: ", err)
	}
}

// frontendRedirects are the redirect URIs Keycloak gets for logins and action mails
func frontendRedirects(settings *ent.Settings) []keycloak.RedirectTarget {
	frontend := strings.TrimRight(config.Config.FrontendURL, "/")
	if frontend == "" {
		return nil
	}
	redirects := []keycloak.RedirectTarget{
		{Name: "Login Backoffice", URI: frontend + "/backoffice"},
		{Name: "Mails an Verkäufer*innen", URI: frontend + "/me"},
	}
	if settings != nil && settings.OnlinePaperUrl != "" {
		redirects = append(redirects, keycloak.RedirectTarget{Name: "Mails an Kund*innen", URI: settings.OnlinePaperUrl})
	}
	return redirects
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
			Message: "Nicht aus der Datenbank lesbar: " + settingsErr.Error()})
		return s
	}

	inviteURL, apiKey := settings.WordPressInviteURL, settings.WordPressInviteAPIKey
	if u, err := url.Parse(inviteURL); err == nil {
		s.Summary = u.Scheme + "://" + u.Host + u.Path
	}
	if apiKey == "" {
		s.Add(health.Check{ID: "config", Title: "Einstellungen", Status: health.Error,
			Message: "Kein API-Schlüssel eingetragen."})
		return s
	}

	if _, err := wordpress.LookupIssue(inviteURL, apiKey, wordPressHealthIssue); err != nil {
		s.Add(health.Check{ID: "api", Title: "Plugin und API-Schlüssel", Status: health.Error, Message: wordPressAPIMessage(err)})
		return s
	}
	s.Add(health.Check{ID: "api", Title: "Plugin und API-Schlüssel", Status: health.OK,
		Message: "Erreichbar, Schlüssel gültig."})

	s.Add(wordPressIssuesCheck(inviteURL, apiKey, licenseGroups, licenseGroupsErr))
	s.Add(onlinePaperCheck(settings.OnlinePaperUrl))
	return s
}

func wordPressIssuesCheck(inviteURL, apiKey string, licenseGroups []string, licenseGroupsErr error) health.Check {
	c := health.Check{ID: "issues", Title: "Ausgaben in WordPress", Status: health.OK}
	if licenseGroupsErr != nil {
		c.Status = health.Error
		c.Message = "Lizenzgruppen nicht aus der Datenbank lesbar: " + licenseGroupsErr.Error()
		return c
	}
	if len(licenseGroups) == 0 {
		c.Message = "Keine Lizenzgruppen."
		return c
	}
	for _, lg := range licenseGroups {
		if wordpress.IssueNumber(lg) == "" {
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, lg+": ungültiger Name")
			continue
		}
		issue, err := wordpress.LookupIssue(inviteURL, apiKey, lg)
		switch {
		case err != nil:
			c.Status = health.Error
			c.Details = append(c.Details, lg+": "+wordPressAPIMessage(err))
		case !issue.Exists:
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, lg+": fehlt")
		case !issue.Published:
			c.Status = health.Worst(c.Status, health.Warning)
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“ nicht veröffentlicht", lg, issue.Title))
		case issue.IsDemo:
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“ (Demo)", lg, issue.Title))
		default:
			c.Details = append(c.Details, fmt.Sprintf("%s: „%s“", lg, issue.Title))
		}
	}
	switch c.Status {
	case health.OK:
		c.Message = "Alle veröffentlicht."
	case health.Warning:
		c.Message = "Nicht alle veröffentlicht:"
	default:
		c.Message = "Nachschlagen fehlgeschlagen:"
	}
	return c
}

func onlinePaperCheck(onlinePaperURL string) health.Check {
	c := health.Check{ID: "online-paper", Title: "Onlineausgabe", Status: health.OK}
	if onlinePaperURL == "" {
		c.Status = health.Warning
		c.Message = "Keine URL eingetragen."
		return c
	}
	req, err := http.NewRequest(http.MethodGet, onlinePaperURL, nil)
	if err != nil {
		c.Status = health.Error
		c.Message = "Ungültige URL: " + err.Error()
		return c
	}
	req.Header.Set("User-Agent", "augustina-backend")
	client := http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		c.Status = health.Error
		c.Message = "Nicht erreichbar: " + err.Error()
		return c
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		c.Status = health.Error
		c.Message = fmt.Sprintf("%s antwortet mit Status %d.", onlinePaperURL, resp.StatusCode)
		return c
	}
	c.Message = onlinePaperURL
	return c
}

func mailServerHealth() health.Section {
	cfg := config.Config
	s := health.NewSection("mail", "Mailserver", "")
	if cfg.SMTPServer != "" {
		s.Summary = fmt.Sprintf("%s:%s · Absender %s", cfg.SMTPServer, cfg.SMTPPort, cfg.SMTPSenderAddress)
	}

	c := health.Check{ID: "connection", Title: "Verbindung", Status: health.Error}
	res, err := checkMailServer()
	var checkErr *mailer.CheckError
	if errors.As(err, &checkErr) {
		switch checkErr.Step {
		case mailer.CheckStepConfig:
			c.Message = "Nicht eingerichtet, " + strings.TrimPrefix(checkErr.Err.Error(), "not set: ") + " fehlt."
		case mailer.CheckStepConnect:
			c.Message = fmt.Sprintf("%s nicht erreichbar: %v", res.Address, checkErr.Err)
		case mailer.CheckStepTLS:
			c.Message = "STARTTLS fehlgeschlagen: " + checkErr.Err.Error()
		case mailer.CheckStepAuth:
			c.Message = fmt.Sprintf("Anmeldung als %s abgelehnt: %v", cfg.SMTPUsername, checkErr.Err)
		case mailer.CheckStepSender:
			c.Message = fmt.Sprintf("Absender %s abgelehnt: %v", cfg.SMTPSenderAddress, checkErr.Err)
		default:
			c.Status = health.Warning
			c.Message = "Nicht sauber beendet: " + checkErr.Err.Error()
		}
		s.Add(c)
		return s
	}
	if err != nil {
		c.Message = "Nicht prüfbar: " + err.Error()
		s.Add(c)
		return s
	}

	login := "ohne Anmeldung"
	if res.Authenticated {
		login = "angemeldet als " + cfg.SMTPUsername
	}
	c.Status = health.OK
	switch res.Encryption {
	case mailer.EncryptionTLS:
		c.Message = fmt.Sprintf("TLS, %s.", login)
	case mailer.EncryptionSTARTTLS:
		c.Message = fmt.Sprintf("STARTTLS, %s.", login)
	default:
		c.Status = health.Warning
		c.Message = fmt.Sprintf("Unverschlüsselt, %s.", login)
	}
	s.Add(c)
	return s
}
