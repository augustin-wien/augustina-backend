package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/captcha"
	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/keycloak"
	"github.com/augustin-wien/augustina-backend/mailer"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/stretchr/testify/require"
	"gopkg.in/guregu/null.v4"
)

func solvedCaptcha(t *testing.T) string {
	t.Helper()
	payload, err := captcha.Solve()
	require.NoError(t, err)
	return payload
}

// recordMails keeps queued mails from being sent and returns them
func recordMails(t *testing.T) func() []*mailer.EmailRequest {
	var mu sync.Mutex
	var sent []*mailer.EmailRequest
	origSend := mailer.Send
	t.Cleanup(func() { mailer.Send = origSend })
	mailer.Send = func(m *mailer.EmailRequest) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, m)
		return true, nil
	}
	return func() []*mailer.EmailRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]*mailer.EmailRequest(nil), sent...)
	}
}

func TestNewsletterPublicEndpointsNeedTheNewsletterEnabled(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })

	utils.TestRequest(t, r, "GET", "/api/newsletter/captcha/", nil, 404)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "a@example.com"}, 404)
	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", newsletterTokenRequest{Token: "x"}, 404)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Token: "x"}, 404)
}

func TestNewsletterSignUpFlow(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	recordMails(t)
	setNewsletterEnabled(t, true)

	res := utils.TestRequest(t, r, "GET", "/api/newsletter/captcha/", nil, 200)
	require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	var challenge map[string]any
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &challenge))
	require.Contains(t, challenge, "parameters")
	require.Contains(t, challenge, "signature")

	// Refused requests
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", "kein json", 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "ungültig", Captcha: solvedCaptcha(t)}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: "Lea", LastName: "Lang"}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", LastName: "Lang", Captcha: solvedCaptcha(t)}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: "Lea", Captcha: solvedCaptcha(t)}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: " ", LastName: "\t", Captcha: solvedCaptcha(t)}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: "Lea", LastName: "Lang", Captcha: "falsch"}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: strings.Repeat("a", 101), LastName: "Lang", Captcha: solvedCaptcha(t)}, 400)
	_, err := newsletterSubscriberByEmail("leser@example.com")
	require.Error(t, err, "nothing is stored for a refused sign-up")

	// Signing up
	payload := solvedCaptcha(t)
	res = utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "Leser@Example.com", FirstName: "Lea", LastName: "Lang", Captcha: payload}, 200)
	require.JSONEq(t, `{"OK":true}`, res.Body.String())
	sub, err := newsletterSubscriberByEmail("leser@example.com")
	require.NoError(t, err)
	require.Equal(t, database.NewsletterPending, sub.Status)
	require.Equal(t, database.NewsletterSourceForm, sub.Source)
	require.Equal(t, "Lea", sub.Firstname)

	// The same captcha solution only works once
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "andere@example.com", FirstName: "Ari", LastName: "Ander", Captcha: payload}, 400)

	// Confirming
	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", "kein json", 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", newsletterTokenRequest{Token: "unbekannt"}, 404)
	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", newsletterTokenRequest{Token: sub.Token}, 200)
	sub, err = newsletterSubscriberByEmail("leser@example.com")
	require.NoError(t, err)
	require.Equal(t, database.NewsletterConfirmed, sub.Status)
	require.NotNil(t, sub.ConfirmedAt)

	// Signing up again reveals nothing
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "leser@example.com", FirstName: "Lea", LastName: "Lang", Captcha: solvedCaptcha(t)}, 200)

	// An expired confirmation link
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribe/", newsletterSubscribeRequest{Email: "spaet@example.com", FirstName: "Sami", LastName: "Spät", Captcha: solvedCaptcha(t)}, 200)
	late, err := newsletterSubscriberByEmail("spaet@example.com")
	require.NoError(t, err)
	require.NoError(t, late.Update().SetRequestedAt(time.Now().Add(-database.NewsletterConfirmationTTL-time.Hour)).Exec(context.Background()))
	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", newsletterTokenRequest{Token: late.Token}, 410)

	// Unsubscribing with the link
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", "kein json", 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Token: "unbekannt"}, 404)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Token: sub.Token}, 200)
	sub, err = newsletterSubscriberByEmail("leser@example.com")
	require.NoError(t, err)
	require.Equal(t, database.NewsletterUnsubscribed, sub.Status)

	// Unsubscribing with the address needs a captcha, and an unknown address is no error
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Email: "spaet@example.com"}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Email: "ungültig", Captcha: solvedCaptcha(t)}, 400)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Email: "niemand@example.com", Captcha: solvedCaptcha(t)}, 200)
	utils.TestRequest(t, r, "POST", "/api/newsletter/unsubscribe/", newsletterUnsubscribeRequest{Email: "SPAET@example.com", Captcha: solvedCaptcha(t)}, 200)
	late, err = newsletterSubscriberByEmail("spaet@example.com")
	require.NoError(t, err)
	require.Equal(t, database.NewsletterUnsubscribed, late.Status)
}

func TestNewsletterAdmin(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	recordMails(t)

	// Only for the backoffice
	utils.TestRequest(t, r, "GET", "/api/newsletter/subscribers/", nil, 401)
	utils.TestRequest(t, r, "POST", "/api/newsletter/subscribers/", newsletterAdminCreateRequest{Email: "a@example.com"}, 401)
	utils.TestRequest(t, r, "DELETE", "/api/newsletter/subscribers/1/", nil, 401)
	utils.TestRequest(t, r, "PUT", "/api/newsletter/subscribers/synced/", newsletterSyncedRequest{IDs: []int{1}, Synced: true}, 401)

	// Adding works while the newsletter is switched off, and starts the double opt-in
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/", "kein json", 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/", newsletterAdminCreateRequest{Email: "ungültig"}, 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/", newsletterAdminCreateRequest{Email: "a@example.com", LastName: strings.Repeat("b", 101)}, 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/", newsletterAdminCreateRequest{Email: "anna@example.com", FirstName: "Anna"}, 200, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/", newsletterAdminCreateRequest{Email: "bert@example.com"}, 200, adminUserToken)

	utils.TestRequestWithAuth(t, r, "GET", "/api/newsletter/subscribers/?status=kaputt", nil, 400, adminUserToken)
	res := utils.TestRequestWithAuth(t, r, "GET", "/api/newsletter/subscribers/?status=pending", nil, 200, adminUserToken)
	var list database.NewsletterSubscriberList
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(t, list.Subscribers, 2)
	require.Equal(t, 2, list.Counts[database.NewsletterPending])
	require.Equal(t, database.NewsletterSourceBackoffice, list.Subscribers[0].Source)
	require.Contains(t, list.Subscribers[0].UnsubscribeURL, "/newsletter/unsubscribe?token=")
	require.NotContains(t, res.Body.String(), `"token"`)

	res = utils.TestRequestWithAuth(t, r, "GET", "/api/newsletter/subscribers/?search=anna", nil, 200, adminUserToken)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(t, list.Subscribers, 1)
	anna := list.Subscribers[0]

	// Resending, unsubscribing and deleting
	for _, path := range []string{"/resend/", "/unsubscribe/", "/"} {
		method := "POST"
		if path == "/" {
			method = "DELETE"
		}
		utils.TestRequestWithAuth(t, r, method, "/api/newsletter/subscribers/abc"+path, nil, 400, adminUserToken)
		utils.TestRequestWithAuth(t, r, method, "/api/newsletter/subscribers/999999"+path, nil, 404, adminUserToken)
	}
	id := strconv.Itoa(anna.ID)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/"+id+"/resend/", nil, 200, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/"+id+"/unsubscribe/", nil, 200, adminUserToken)
	utils.TestRequestWithAuth(t, r, "POST", "/api/newsletter/subscribers/"+id+"/resend/", nil, 409, adminUserToken)
	utils.TestRequestWithAuth(t, r, "DELETE", "/api/newsletter/subscribers/"+id+"/", nil, 200, adminUserToken)

	res = utils.TestRequestWithAuth(t, r, "GET", "/api/newsletter/subscribers/", nil, 200, adminUserToken)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(t, list.Subscribers, 1)
	require.Equal(t, "bert@example.com", list.Subscribers[0].Email)
}

func TestNewsletterFreeIssueSetting(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })

	putSettingsFields(t, map[string]string{"NewsletterFreeIssueEnabled": "nein"}, 400)
	putSettingsFields(t, map[string]string{"NewsletterFreeIssueEnabled": "true"}, 200)
	res := utils.TestRequest(t, r, "GET", "/api/settings/", nil, 200)
	var public map[string]map[string]any
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &public))
	require.Equal(t, true, public["Settings"]["NewsletterFreeIssueEnabled"])
}

func TestNewsletterFormTextSettings(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })

	fields := []string{"NewsletterFormTitle", "NewsletterFormIntro", "NewsletterFreeIssueText", "NewsletterConsentText", "NewsletterSuccessText"}
	for _, field := range fields {
		putSettingsFields(t, map[string]string{field: strings.Repeat("ä", maxNewsletterTextLength+1)}, 400)
	}
	settings, err := database.Db.GetSettings()
	require.NoError(t, err)
	require.Empty(t, settings.NewsletterFormTitle)

	putSettingsFields(t, map[string]string{
		"NewsletterFormTitle":     "  Bleib informiert  ",
		"NewsletterFormIntro":     "Einmal im Monat",
		"NewsletterFreeIssueText": "Die nächste Ausgabe gratis",
		"NewsletterConsentText":   strings.Repeat("ä", maxNewsletterTextLength),
		"NewsletterSuccessText":   "Fast geschafft",
	}, 200)

	res := utils.TestRequest(t, r, "GET", "/api/settings/", nil, 200)
	var public map[string]map[string]any
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &public))
	require.Equal(t, "Bleib informiert", public["Settings"]["NewsletterFormTitle"])
	require.Equal(t, "Einmal im Monat", public["Settings"]["NewsletterFormIntro"])
	require.Equal(t, "Die nächste Ausgabe gratis", public["Settings"]["NewsletterFreeIssueText"])
	require.Equal(t, strings.Repeat("ä", maxNewsletterTextLength), public["Settings"]["NewsletterConsentText"])
	require.Equal(t, "Fast geschafft", public["Settings"]["NewsletterSuccessText"])

	putSettingsFields(t, map[string]string{"NewsletterCustomCSS": strings.Repeat("a", maxNewsletterCSSLength+1)}, 400)
	css := ".newsletter-signup { background: transparent; }"
	putSettingsFields(t, map[string]string{"NewsletterCustomCSS": "\n" + css + "\n"}, 200)
	res = utils.TestRequest(t, r, "GET", "/api/settings/", nil, 200)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &public))
	require.Equal(t, css, public["Settings"]["NewsletterCustomCSS"])

	putSettingsFields(t, map[string]string{"NewsletterFormTitle": "   "}, 200)
	settings, err = database.Db.GetSettings()
	require.NoError(t, err)
	require.Empty(t, settings.NewsletterFormTitle)
	require.Equal(t, "Einmal im Monat", settings.NewsletterFormIntro)
}

// confirmedSubscriber signs up and confirms an address
func confirmedSubscriber(t *testing.T, email string) {
	t.Helper()
	require.NoError(t, database.Db.SubscribeToNewsletter(email, "", "", database.NewsletterSourceForm))
	sub, err := newsletterSubscriberByEmail(email)
	require.NoError(t, err)
	_, err = database.Db.ConfirmNewsletterSubscription(sub.Token)
	require.NoError(t, err)
}

func notifyAbonnents(t *testing.T, issueID int) NotifyAbonementsResponse {
	t.Helper()
	res := utils.TestRequestWithAuth(t, r, "POST", "/api/items/"+strconv.Itoa(issueID)+"/notify-abonements/", nil, 200, adminUserToken)
	var response NotifyAbonementsResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &response))
	return response
}

func mailsTo(sent []*mailer.EmailRequest, email, subjectPrefix string) []*mailer.EmailRequest {
	var out []*mailer.EmailRequest
	for _, m := range sent {
		if len(m.To()) == 1 && m.To()[0] == email && strings.HasPrefix(m.Subject(), subjectPrefix) {
			out = append(out, m)
		}
	}
	return out
}

func TestNotifyAbonementsNewsletterFreeIssue(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })

	origFrontend := config.Config.FrontendURL
	t.Cleanup(func() { config.Config.FrontendURL = origFrontend })
	config.Config.FrontendURL = "https://frontend.test"
	sent := recordMails(t)
	origBuild := database.BuildEmailRequestFromTemplate
	t.Cleanup(func() { database.BuildEmailRequestFromTemplate = origBuild })
	database.BuildEmailRequestFromTemplate = func(name string, to []string, data interface{}) (*mailer.EmailRequest, error) {
		url, _ := data.(map[string]interface{})["URL"].(string)
		return mailer.NewRequest(to, name, "<a href=\""+url+"\">lesen</a>")
	}

	pdfID, err := database.Db.CreatePDF(database.PDF{Path: "/tmp/free.pdf", Timestamp: time.Now()})
	require.NoError(t, err)
	licenseID, err := database.Db.CreateItem(database.Item{
		Name: "Free PDF License", Description: "Test item", Price: 100, Type: "license_item",
		IsLicenseItem: true, IsPDFItem: true, PDF: null.IntFrom(pdfID), LicenseGroup: null.StringFrom("9703"),
	})
	require.NoError(t, err)
	issueID, err := database.Db.CreateItem(database.Item{
		Name: "Free PDF Issue", Description: "Test item", Price: 300, Type: "online_issue",
		LicenseGroup: null.StringFrom("9703"), LicenseItem: null.IntFrom(int64(licenseID)),
	})
	require.NoError(t, err)
	groupPath := "/" + keycloak.KeycloakClient.CustomerGroup + "/" + keycloak.KeycloakClient.NewspaperGroup + "/9703"
	t.Cleanup(func() { _ = keycloak.KeycloakClient.DeleteSubGroupByPath(groupPath) })

	// An abonnent who is also subscribed gets the abonnent mail only
	customer, err := database.Db.CreateCustomer(&database.Customer{Email: "abonnent@example.com"})
	require.NoError(t, err)
	_, err = database.Db.CreateAbonement(&database.Abonement{
		CustomerID: customer.ID, FromDate: time.Now().AddDate(0, -1, 0), ToDate: time.Now().AddDate(0, 1, 0), Status: "active",
	})
	require.NoError(t, err)
	confirmedSubscriber(t, "abonnent@example.com")
	confirmedSubscriber(t, "leserin@example.com")
	require.NoError(t, database.Db.SubscribeToNewsletter("offen@example.com", "", "", database.NewsletterSourceForm))

	// Off by default
	setNewsletterEnabled(t, true)
	require.Equal(t, 0, notifyAbonnents(t, issueID).NewsletterRecipients)

	putSettingsFields(t, map[string]string{"NewsletterFreeIssueEnabled": "true"}, 200)
	response := notifyAbonnents(t, issueID)
	require.Equal(t, 0, response.Recipients, "the abonnent was mailed before")
	require.Equal(t, 1, response.NewsletterRecipients)

	require.Eventually(t, func() bool {
		return len(mailsTo(sent(), "leserin@example.com", "newsletterFreeIssue")) == 1
	}, 5*time.Second, 50*time.Millisecond)
	require.Empty(t, mailsTo(sent(), "abonnent@example.com", "newsletterFreeIssue"))
	require.Empty(t, mailsTo(sent(), "offen@example.com", "newsletterFreeIssue"))
	body := mailsTo(sent(), "leserin@example.com", "newsletterFreeIssue")[0].Body()
	require.Contains(t, body, "https://frontend.test/pdf/", "the PDF is mailed as a personal download link")

	sub, err := newsletterSubscriberByEmail("leserin@example.com")
	require.NoError(t, err)
	require.Equal(t, issueID, *sub.FreeIssueItemID)

	// One free issue per subscriber
	require.Equal(t, 0, notifyAbonnents(t, issueID).NewsletterRecipients)

	// Switching the newsletter off stops it too
	confirmedSubscriber(t, "spaeter@example.com")
	setNewsletterEnabled(t, false)
	require.Equal(t, 0, notifyAbonnents(t, issueID).NewsletterRecipients)
}

type fakeNewsletterAccounts struct {
	mu     sync.Mutex
	groups map[string][]string
}

func (f *fakeNewsletterAccounts) GetOrCreateUser(email string) (string, bool, error) {
	return "kc-" + email, true, nil
}
func (f *fakeNewsletterAccounts) AssignGroup(string, string) error { return nil }
func (f *fakeNewsletterAccounts) AssignDigitalLicenseGroup(userID, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[userID] = append(f.groups[userID], group)
	return nil
}

// An issue that is no PDF is granted like a purchase, and without the mail template the
// fallback mail goes out
func TestNotifyAbonementsNewsletterFreeIssueGrantsAccess(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	sent := recordMails(t)

	accounts := &fakeNewsletterAccounts{groups: map[string][]string{}}
	origAccounts, origBuild := database.NewsletterAccounts, database.BuildEmailRequestFromTemplate
	t.Cleanup(func() {
		database.NewsletterAccounts, database.BuildEmailRequestFromTemplate = origAccounts, origBuild
	})
	database.NewsletterAccounts = accounts
	database.BuildEmailRequestFromTemplate = func(string, []string, interface{}) (*mailer.EmailRequest, error) {
		return nil, errors.New("template missing")
	}
	require.NoError(t, database.Db.EntClient.Settings.Update().SetOnlinePaperUrl("https://zeitung.test").Exec(context.Background()))

	issueID, err := database.Db.CreateItem(database.Item{
		Name: "Free Online Issue", Description: "Test item", Price: 300, Type: "online_issue",
		LicenseGroup: null.StringFrom("9704"),
	})
	require.NoError(t, err)
	groupPath := "/" + keycloak.KeycloakClient.CustomerGroup + "/" + keycloak.KeycloakClient.NewspaperGroup + "/9704"
	t.Cleanup(func() { _ = keycloak.KeycloakClient.DeleteSubGroupByPath(groupPath) })

	setNewsletterEnabled(t, true)
	putSettingsFields(t, map[string]string{"NewsletterFreeIssueEnabled": "true"}, 200)
	confirmedSubscriber(t, "gast@example.com")

	require.Equal(t, 1, notifyAbonnents(t, issueID).NewsletterRecipients)
	require.Eventually(t, func() bool {
		return len(mailsTo(sent(), "gast@example.com", "Deine Gratis-Ausgabe: Free Online Issue")) == 1
	}, 5*time.Second, 50*time.Millisecond)
	body := mailsTo(sent(), "gast@example.com", "Deine Gratis-Ausgabe")[0].Body()
	require.Contains(t, body, "https://zeitung.test")
	require.Contains(t, body, "/newsletter/unsubscribe?token=")

	customer, err := database.Db.GetCustomerByEmail("gast@example.com")
	require.NoError(t, err)
	require.Equal(t, []string{"9704"}, customer.LicenseGroups)
	accounts.mu.Lock()
	require.Equal(t, []string{"9704"}, accounts.groups["kc-gast@example.com"])
	accounts.mu.Unlock()
}

func TestNewsletterSyncedMark(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	recordMails(t)

	require.NoError(t, database.Db.SubscribeToNewsletter("anna@example.com", "", "", database.NewsletterSourceForm))
	list, err := database.Db.ListNewsletterSubscribers(database.NewsletterSubscriberFilter{})
	require.NoError(t, err)
	id := list.Subscribers[0].ID
	require.NoError(t, database.Db.UnsubscribeNewsletterByID(id))

	utils.TestRequestWithAuth(t, r, "PUT", "/api/newsletter/subscribers/synced/", "kein json", 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "PUT", "/api/newsletter/subscribers/synced/", newsletterSyncedRequest{Synced: true}, 400, adminUserToken)
	utils.TestRequestWithAuth(t, r, "PUT", "/api/newsletter/subscribers/synced/", newsletterSyncedRequest{IDs: make([]int, database.MaxNewsletterSyncBatch+1), Synced: true}, 400, adminUserToken)

	res := utils.TestRequestWithAuth(t, r, "PUT", "/api/newsletter/subscribers/synced/", newsletterSyncedRequest{IDs: []int{id}, Synced: true}, 200, adminUserToken)
	var answer NewsletterSyncedResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &answer))
	require.Equal(t, 1, answer.Updated)

	res = utils.TestRequestWithAuth(t, r, "GET", "/api/newsletter/subscribers/", nil, 200, adminUserToken)
	var listed database.NewsletterSubscriberList
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &listed))
	require.NotNil(t, listed.Subscribers[0].SyncedAt)

	res = utils.TestRequestWithAuth(t, r, "PUT", "/api/newsletter/subscribers/synced/", newsletterSyncedRequest{IDs: []int{id}, Synced: false}, 200, adminUserToken)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &answer))
	require.Equal(t, 1, answer.Updated)
}
