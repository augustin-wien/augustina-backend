package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	"github.com/augustin-wien/augustina-backend/health"
	"github.com/augustin-wien/augustina-backend/keycloak"
	"github.com/augustin-wien/augustina-backend/mailer"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/stretchr/testify/require"
	"gopkg.in/guregu/null.v4"
)

const systemHealthPath = "/api/settings/system/health/"

// fakeWordPress answers issue lookups of the augustin-ki plugin; issues maps an
// issue number to its JSON, every other number does not exist
type fakeWordPress struct {
	issues     map[string]string
	status     map[string]int // issue number -> error status
	onlineCode int            // status of the online paper page
}

func (f *fakeWordPress) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/online" {
			w.WriteHeader(max(f.onlineCode, http.StatusOK))
			return
		}
		number, ok := strings.CutPrefix(r.URL.Path, "/wp-json/augustin/v1/shop/issue/")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"rest_forbidden","message":"Invalid API key"}`))
			return
		}
		if s := f.status[number]; s != 0 {
			w.WriteHeader(s)
			return
		}
		if issue, ok := f.issues[number]; ok {
			_, _ = w.Write([]byte(issue))
			return
		}
		_, _ = w.Write([]byte(`{"exists":false,"issue_number":"` + number + `"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wordPressSettings(srv *httptest.Server) *ent.Settings {
	return &ent.Settings{
		WordPressInviteURL:    srv.URL + "/wp-json/augustin/v1/shop/create-invite",
		WordPressInviteAPIKey: "key",
		OnlinePaperUrl:        srv.URL + "/online",
	}
}

func sectionCheck(t *testing.T, s health.Section, id string) health.Check {
	t.Helper()
	for _, c := range s.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %s missing in %+v", id, s.Checks)
	return health.Check{}
}

func reportSection(t *testing.T, r health.Report, id string) health.Section {
	t.Helper()
	for _, s := range r.Sections {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("section %s missing in %+v", id, r.Sections)
	return health.Section{}
}

func stubMailCheck(t *testing.T, res mailer.CheckResult, err error) {
	t.Helper()
	orig := checkMailServer
	checkMailServer = func() (mailer.CheckResult, error) { return res, err }
	t.Cleanup(func() { checkMailServer = orig })
}

func getSystemHealthReport(t *testing.T) health.Report {
	t.Helper()
	res := utils.TestRequestWithAuth(t, r, "GET", systemHealthPath, nil, 200, adminUserToken)
	var report health.Report
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &report))
	return report
}

func TestWordPressHealthAllOK(t *testing.T) {
	srv := (&fakeWordPress{issues: map[string]string{
		"digital_edition": `{"exists":true,"title":"Ausgabe 600","published":true}`,
		"demo":            `{"exists":true,"title":"Demo","published":true,"is_demo":true}`,
	}}).start(t)

	s := wordPressHealth(wordPressSettings(srv), nil, []string{"digital_edition", "demo"}, nil)
	require.Equal(t, health.OK, s.Status, "%+v", s.Checks)
	require.Equal(t, srv.URL+"/wp-json/augustin/v1/shop/create-invite", s.Summary)
	require.Len(t, s.Checks, 3)
	issues := sectionCheck(t, s, "issues")
	require.Equal(t, []string{"digital_edition: „Ausgabe 600“", "demo: „Demo“ (Demo)"}, issues.Details)
	require.Equal(t, srv.URL+"/online", sectionCheck(t, s, "online-paper").Message)
}

func TestWordPressHealthWithoutAPIKey(t *testing.T) {
	s := wordPressHealth(&ent.Settings{WordPressInviteURL: "https://wp.example.com/wp-json/augustin/v1/shop/create-invite"}, nil, nil, nil)
	require.Equal(t, health.Error, s.Status)
	require.Equal(t, "https://wp.example.com/wp-json/augustin/v1/shop/create-invite", s.Summary)
	require.Contains(t, sectionCheck(t, s, "config").Message, "Kein API-Schlüssel")
	require.Len(t, s.Checks, 1)
}

func TestWordPressHealthSettingsUnreadable(t *testing.T) {
	s := wordPressHealth(nil, errors.New("db down"), nil, nil)
	require.Equal(t, health.Error, s.Status)
	require.Contains(t, sectionCheck(t, s, "config").Message, "db down")
}

func TestWordPressHealthAPIFails(t *testing.T) {
	srv := (&fakeWordPress{}).start(t)

	settings := wordPressSettings(srv)
	settings.WordPressInviteAPIKey = "wrong"
	s := wordPressHealth(settings, nil, nil, nil)
	require.Equal(t, health.Error, s.Status)
	require.Contains(t, sectionCheck(t, s, "api").Message, "API-Schlüssel abgelehnt")
	require.Len(t, s.Checks, 1, "nothing else is checked when the API fails")

	settings = wordPressSettings(srv)
	settings.WordPressInviteURL = "http://127.0.0.1:1/wp-json/augustin/v1/shop/create-invite"
	s = wordPressHealth(settings, nil, nil, nil)
	require.Contains(t, sectionCheck(t, s, "api").Message, "nicht erreichbar")

	settings = wordPressSettings(srv)
	settings.WordPressInviteURL = srv.URL + "/wp-json/other"
	s = wordPressHealth(settings, nil, nil, nil)
	require.Contains(t, sectionCheck(t, s, "api").Message, "/create-invite")
}

func TestWordPressHealthIssues(t *testing.T) {
	srv := (&fakeWordPress{
		issues: map[string]string{"draft": `{"exists":true,"title":"Entwurf","published":false}`},
		status: map[string]int{"broken": http.StatusInternalServerError},
	}).start(t)
	settings := wordPressSettings(srv)

	c := wordPressIssuesCheck(settings.WordPressInviteURL, "key", []string{"missing", "draft", "not valid!"}, nil)
	require.Equal(t, health.Warning, c.Status)
	require.Equal(t, "Nicht alle veröffentlicht:", c.Message)
	require.Equal(t, []string{
		"missing: fehlt",
		"draft: „Entwurf“ nicht veröffentlicht",
		"not valid!: ungültiger Name",
	}, c.Details)

	c = wordPressIssuesCheck(settings.WordPressInviteURL, "key", []string{"missing", "broken"}, nil)
	require.Equal(t, health.Error, c.Status)
	require.Equal(t, "Nachschlagen fehlgeschlagen:", c.Message)
	require.Contains(t, c.Details[1], "Status 500")

	c = wordPressIssuesCheck(settings.WordPressInviteURL, "key", nil, nil)
	require.Equal(t, health.OK, c.Status)
	require.Equal(t, "Keine Lizenzgruppen.", c.Message)

	c = wordPressIssuesCheck(settings.WordPressInviteURL, "key", nil, errors.New("db down"))
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "db down")
}

func TestOnlinePaperCheck(t *testing.T) {
	srv := (&fakeWordPress{onlineCode: http.StatusNotFound}).start(t)

	c := onlinePaperCheck(srv.URL + "/online")
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "Status 404")

	c = onlinePaperCheck("")
	require.Equal(t, health.Warning, c.Status)

	c = onlinePaperCheck("http://[::1")
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "Ungültige URL")

	c = onlinePaperCheck("http://127.0.0.1:1/")
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "Nicht erreichbar")
}

func TestMailServerHealth(t *testing.T) {
	origConfig := config.Config
	t.Cleanup(func() { config.Config = origConfig })
	config.Config.SMTPServer = "mail.example.com"
	config.Config.SMTPPort = "587"
	config.Config.SMTPUsername = "user@example.com"
	config.Config.SMTPSenderAddress = "noreply@example.com"
	addr := "mail.example.com:587"

	cases := []struct {
		name    string
		res     mailer.CheckResult
		err     error
		status  string
		message string
	}{
		{"starttls", mailer.CheckResult{Address: addr, Encryption: mailer.EncryptionSTARTTLS, Authenticated: true}, nil,
			health.OK, "STARTTLS, angemeldet als user@example.com."},
		{"tls", mailer.CheckResult{Address: addr, Encryption: mailer.EncryptionTLS}, nil, health.OK, "TLS, ohne Anmeldung."},
		{"unencrypted", mailer.CheckResult{Address: addr, Encryption: mailer.EncryptionNone}, nil, health.Warning, "Unverschlüsselt, ohne Anmeldung."},
		{"config", mailer.CheckResult{}, &mailer.CheckError{Step: mailer.CheckStepConfig, Err: errors.New("not set: SMTP_PORT")}, health.Error, "Nicht eingerichtet, SMTP_PORT fehlt."},
		{"connect", mailer.CheckResult{Address: addr}, &mailer.CheckError{Step: mailer.CheckStepConnect, Err: errors.New("timeout")}, health.Error, addr + " nicht erreichbar: timeout"},
		{"tls fails", mailer.CheckResult{Address: addr}, &mailer.CheckError{Step: mailer.CheckStepTLS, Err: errors.New("bad cert")}, health.Error, "STARTTLS fehlgeschlagen: bad cert"},
		{"auth", mailer.CheckResult{Address: addr}, &mailer.CheckError{Step: mailer.CheckStepAuth, Err: errors.New("535")}, health.Error, "Anmeldung als user@example.com abgelehnt: 535"},
		{"sender", mailer.CheckResult{Address: addr}, &mailer.CheckError{Step: mailer.CheckStepSender, Err: errors.New("550")}, health.Error, "Absender noreply@example.com abgelehnt: 550"},
		{"shutdown", mailer.CheckResult{Address: addr}, &mailer.CheckError{Step: mailer.CheckStepShutdown, Err: errors.New("500")}, health.Warning, "Nicht sauber beendet: 500"},
		{"other error", mailer.CheckResult{}, errors.New("boom"), health.Error, "Nicht prüfbar: boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubMailCheck(t, tc.res, tc.err)
			s := mailServerHealth()
			require.Equal(t, "mail.example.com:587 · Absender noreply@example.com", s.Summary)
			c := sectionCheck(t, s, "connection")
			require.Equal(t, tc.status, c.Status)
			require.Equal(t, tc.message, c.Message)
		})
	}

	config.Config.SMTPServer = ""
	stubMailCheck(t, mailer.CheckResult{}, &mailer.CheckError{Step: mailer.CheckStepConfig, Err: errors.New("not set: SMTP_SERVER")})
	require.Empty(t, mailServerHealth().Summary)
}

func TestSystemHealth(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())

	srv := (&fakeWordPress{}).start(t)
	settings, err := database.Db.GetSettings()
	require.NoError(t, err)
	settings.WordPressInviteURL = srv.URL + "/wp-json/augustin/v1/shop/create-invite"
	settings.WordPressInviteAPIKey = "key"
	settings.OnlinePaperUrl = srv.URL + "/online"
	require.NoError(t, database.Db.UpdateSettings(settings))
	_, err = database.Db.CreateItem(database.Item{
		Name: "health-issue", Description: "Test item", Price: 100, Type: "online_issue",
		LicenseGroup: null.StringFrom("health_check_unknown_group"),
	})
	require.NoError(t, err)
	stubMailCheck(t, mailer.CheckResult{Address: "mail:587", Encryption: mailer.EncryptionSTARTTLS}, nil)

	report := getSystemHealthReport(t)
	require.Len(t, report.Sections, 3)
	require.NotEqual(t, health.OK, report.Status)

	kc := reportSection(t, report, "keycloak")
	require.Contains(t, kc.Summary, keycloak.KeycloakClient.Realm)
	require.Equal(t, health.OK, sectionCheck(t, kc, "connection").Status)
	require.Equal(t, health.OK, sectionCheck(t, kc, "users").Status)
	require.Equal(t, health.OK, sectionCheck(t, kc, "groups").Status)
	require.NotEmpty(t, sectionCheck(t, kc, "frontend-client").Message)
	lg := sectionCheck(t, kc, "license-groups")
	require.Equal(t, health.Warning, lg.Status)
	require.Contains(t, lg.Details, "/customer/newspapers/health_check_unknown_group")

	wp := reportSection(t, report, "wordpress")
	require.Equal(t, health.OK, sectionCheck(t, wp, "api").Status)
	require.Contains(t, sectionCheck(t, wp, "issues").Details, "health_check_unknown_group: fehlt")

	require.Equal(t, health.OK, reportSection(t, report, "mail").Status)

	// Switching the module off empties the invite URL; WordPress is then not checked
	settings.WordPressInviteURL = ""
	require.NoError(t, database.Db.UpdateSettings(settings))
	report = getSystemHealthReport(t)
	require.Len(t, report.Sections, 2)
	for _, s := range report.Sections {
		require.NotEqual(t, "wordpress", s.ID)
	}
}

func TestSystemHealthAccess(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	utils.TestRequest(t, r, "GET", systemHealthPath, nil, 401)
	_, vendorToken := loginAs(t, "health-vendor@example.com", keycloak.KeycloakClient.VendorGroup)
	utils.TestRequestWithAuth(t, r, "GET", systemHealthPath, nil, 403, vendorToken)
}

func TestSystemHealthDatabaseError(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	withBrokenDatabase(t)
	stubMailCheck(t, mailer.CheckResult{Encryption: mailer.EncryptionTLS}, nil)

	report := getSystemHealthReport(t)
	require.Equal(t, health.Error, report.Status)
	lg := sectionCheck(t, reportSection(t, report, "keycloak"), "license-groups")
	require.Equal(t, health.Error, lg.Status)
	require.Contains(t, lg.Message, "Datenbank")
	require.Equal(t, health.Error, sectionCheck(t, reportSection(t, report, "wordpress"), "config").Status)
}

func TestSystemHealthKeycloakAdminAPIFails(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	withFailingKeycloakAdmin(t)
	stubMailCheck(t, mailer.CheckResult{Encryption: mailer.EncryptionTLS}, nil)

	report := getSystemHealthReport(t)
	require.Equal(t, health.Error, report.Status)
	kc := reportSection(t, report, "keycloak")
	require.Equal(t, health.Error, sectionCheck(t, kc, "users").Status)
}

func TestFrontendRedirects(t *testing.T) {
	origConfig := config.Config
	t.Cleanup(func() { config.Config = origConfig })

	config.Config.FrontendURL = ""
	require.Nil(t, frontendRedirects(&ent.Settings{OnlinePaperUrl: "https://zeitung.example.com"}))

	config.Config.FrontendURL = "https://shop.example.com/"
	require.Equal(t, []keycloak.RedirectTarget{
		{Name: "Login Backoffice", URI: "https://shop.example.com/backoffice"},
		{Name: "Mails an Verkäufer*innen", URI: "https://shop.example.com/me"},
	}, frontendRedirects(nil))

	redirects := frontendRedirects(&ent.Settings{OnlinePaperUrl: "https://zeitung.example.com"})
	require.Len(t, redirects, 3)
	require.Equal(t, "https://zeitung.example.com", redirects[2].URI)
}
