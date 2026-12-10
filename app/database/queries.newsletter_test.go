package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/ent"
	entmailtask "github.com/augustin-wien/augustina-backend/ent/mailtask"
	entsubscriber "github.com/augustin-wien/augustina-backend/ent/newslettersubscriber"
	"github.com/augustin-wien/augustina-backend/mailer"
	"github.com/stretchr/testify/require"
	"gopkg.in/guregu/null.v4"
)

// stubNewsletterMails renders mails without DB templates and keeps them from being sent
func stubNewsletterMails(t *testing.T) *[]sentMail {
	built := []sentMail{}
	origBuild, origSend, origFrontend := BuildEmailRequestFromTemplate, mailer.Send, config.Config.FrontendURL
	t.Cleanup(func() {
		BuildEmailRequestFromTemplate, mailer.Send, config.Config.FrontendURL = origBuild, origSend, origFrontend
	})
	config.Config.FrontendURL = "https://shop.test/"
	BuildEmailRequestFromTemplate = func(name string, to []string, data interface{}) (*mailer.EmailRequest, error) {
		built = append(built, sentMail{template: name, to: to, data: data})
		return mailer.NewRequest(to, name, "<p>"+name+"</p>")
	}
	mailer.Send = func(*mailer.EmailRequest) (bool, error) { return true, nil }
	return &built
}

func newsletterSubscriber(t *testing.T, email string) *ent.NewsletterSubscriber {
	t.Helper()
	sub, err := Db.EntClient.NewsletterSubscriber.Query().Where(entsubscriber.Email(email)).Only(context.Background())
	require.NoError(t, err)
	return sub
}

func confirmationMailCount(t *testing.T) int {
	t.Helper()
	n, err := Db.EntClient.MailTask.Query().Where(entmailtask.Kind(MailKindNewsletterConfirm)).Count(context.Background())
	require.NoError(t, err)
	return n
}

func setRequestedAt(t *testing.T, id int, at time.Time) {
	t.Helper()
	require.NoError(t, Db.EntClient.NewsletterSubscriber.UpdateOneID(id).SetRequestedAt(at).Exec(context.Background()))
}

func TestNormalizeNewsletterEmail(t *testing.T) {
	email, err := NormalizeNewsletterEmail("  Leserin@Example.COM ")
	require.NoError(t, err)
	require.Equal(t, "leserin@example.com", email)

	for _, invalid := range []string{"", "  ", "kein-at", "a@b", "Name <a@example.com>", "a@example.com\r\nBcc: x@example.com", strings.Repeat("a", 250) + "@example.com"} {
		_, err := NormalizeNewsletterEmail(invalid)
		require.ErrorIs(t, err, ErrNewsletterInvalidEmail, invalid)
	}
}

func TestSubscribeToNewsletter(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	built := stubNewsletterMails(t)

	require.ErrorIs(t, Db.SubscribeToNewsletter("ungültig", "", "", NewsletterSourceForm), ErrNewsletterInvalidEmail)
	require.Equal(t, 0, confirmationMailCount(t))

	// A new address is pending and gets the confirmation mail
	require.NoError(t, Db.SubscribeToNewsletter("Leserin@Example.com", " Anna ", "Muster", NewsletterSourceForm))
	sub := newsletterSubscriber(t, "leserin@example.com")
	require.Equal(t, NewsletterPending, sub.Status)
	require.Equal(t, NewsletterSourceForm, sub.Source)
	require.Equal(t, "Anna", sub.Firstname)
	require.Nil(t, sub.ConfirmedAt)
	require.NotEmpty(t, sub.Token)
	require.Equal(t, 1, confirmationMailCount(t))
	require.Len(t, *built, 1)
	require.Equal(t, "newsletterConfirmation", (*built)[0].template)
	data := (*built)[0].data.(map[string]interface{})
	require.Equal(t, "https://shop.test/newsletter/confirm?token="+sub.Token, data["ConfirmURL"])
	require.Equal(t, "https://shop.test/newsletter/unsubscribe?token="+sub.Token, data["UnsubscribeURL"])

	// Signing up again right away sends no further mail
	require.NoError(t, Db.SubscribeToNewsletter("leserin@example.com", "", "", NewsletterSourceForm))
	require.Equal(t, 1, confirmationMailCount(t))

	// Later it sends the mail again, with the same link
	setRequestedAt(t, sub.ID, time.Now().Add(-time.Hour))
	require.NoError(t, Db.SubscribeToNewsletter("leserin@example.com", "Anna", "Neu", NewsletterSourceCheckout))
	again := newsletterSubscriber(t, "leserin@example.com")
	require.Equal(t, sub.Token, again.Token)
	require.Equal(t, "Neu", again.Lastname)
	require.Equal(t, NewsletterSourceForm, again.Source)
	require.Equal(t, 2, confirmationMailCount(t))

	// A confirmed address stays as it is and gets no mail
	_, err := Db.ConfirmNewsletterSubscription(sub.Token)
	require.NoError(t, err)
	setRequestedAt(t, sub.ID, time.Now().Add(-time.Hour))
	require.NoError(t, Db.SubscribeToNewsletter("leserin@example.com", "", "", NewsletterSourceForm))
	require.Equal(t, NewsletterConfirmed, newsletterSubscriber(t, "leserin@example.com").Status)
	require.Equal(t, 2, confirmationMailCount(t))

	// An unsubscribed address starts over with a new link
	require.NoError(t, Db.UnsubscribeNewsletterByToken(sub.Token))
	require.NoError(t, Db.SubscribeToNewsletter("leserin@example.com", "", "", NewsletterSourceBackoffice))
	restarted := newsletterSubscriber(t, "leserin@example.com")
	require.Equal(t, NewsletterPending, restarted.Status)
	require.Equal(t, NewsletterSourceBackoffice, restarted.Source)
	require.NotEqual(t, sub.Token, restarted.Token)
	require.Nil(t, restarted.ConfirmedAt)
	require.Nil(t, restarted.UnsubscribedAt)
	require.Equal(t, "Anna", restarted.Firstname, "an empty name keeps the known one")
	require.Equal(t, 3, confirmationMailCount(t))
}

func TestSubscribeToNewsletterFallbackMail(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)
	BuildEmailRequestFromTemplate = func(string, []string, interface{}) (*mailer.EmailRequest, error) {
		return nil, errors.New("template missing")
	}

	require.NoError(t, Db.SubscribeToNewsletter("fallback@example.com", "", "", NewsletterSourceForm))
	task, err := Db.EntClient.MailTask.Query().Where(entmailtask.Kind(MailKindNewsletterConfirm)).Only(context.Background())
	require.NoError(t, err)
	sub := newsletterSubscriber(t, "fallback@example.com")
	require.Contains(t, task.Body, NewsletterConfirmURL(sub.Token))
}

func TestSubscribeToNewsletterTruncatesNames(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	require.NoError(t, Db.SubscribeToNewsletter("lang@example.com", strings.Repeat("ä", 150), "", NewsletterSourceForm))
	require.Equal(t, strings.Repeat("ä", 100), newsletterSubscriber(t, "lang@example.com").Firstname)
}

func TestConfirmNewsletterSubscription(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	_, err := Db.ConfirmNewsletterSubscription("")
	require.ErrorIs(t, err, ErrNewsletterTokenInvalid)
	_, err = Db.ConfirmNewsletterSubscription("unbekannt")
	require.ErrorIs(t, err, ErrNewsletterTokenInvalid)

	require.NoError(t, Db.SubscribeToNewsletter("bestaetigen@example.com", "", "", NewsletterSourceForm))
	sub := newsletterSubscriber(t, "bestaetigen@example.com")

	confirmed, err := Db.ConfirmNewsletterSubscription(" " + sub.Token + " ")
	require.NoError(t, err)
	require.Equal(t, NewsletterConfirmed, confirmed.Status)
	require.NotNil(t, confirmed.ConfirmedAt)

	// Opening the link twice keeps the first confirmation date
	again, err := Db.ConfirmNewsletterSubscription(sub.Token)
	require.NoError(t, err)
	require.True(t, confirmed.ConfirmedAt.Equal(*again.ConfirmedAt))

	// After unsubscribing, the old link no longer confirms
	require.NoError(t, Db.UnsubscribeNewsletterByToken(sub.Token))
	_, err = Db.ConfirmNewsletterSubscription(sub.Token)
	require.ErrorIs(t, err, ErrNewsletterTokenInvalid)
	require.Equal(t, NewsletterUnsubscribed, newsletterSubscriber(t, "bestaetigen@example.com").Status)

	// An old link has expired
	require.NoError(t, Db.SubscribeToNewsletter("alt@example.com", "", "", NewsletterSourceForm))
	old := newsletterSubscriber(t, "alt@example.com")
	setRequestedAt(t, old.ID, time.Now().Add(-NewsletterConfirmationTTL-time.Hour))
	_, err = Db.ConfirmNewsletterSubscription(old.Token)
	require.ErrorIs(t, err, ErrNewsletterTokenExpired)
	require.Equal(t, NewsletterPending, newsletterSubscriber(t, "alt@example.com").Status)
}

func TestUnsubscribeNewsletter(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	require.ErrorIs(t, Db.UnsubscribeNewsletterByToken(""), ErrNewsletterTokenInvalid)
	require.ErrorIs(t, Db.UnsubscribeNewsletterByToken("unbekannt"), ErrNewsletterTokenInvalid)
	require.ErrorIs(t, Db.UnsubscribeNewsletterByEmail("ungültig"), ErrNewsletterInvalidEmail)
	require.NoError(t, Db.UnsubscribeNewsletterByEmail("niemand@example.com"), "an unknown address is no error")
	require.True(t, ent.IsNotFound(Db.UnsubscribeNewsletterByID(999999)))

	for _, email := range []string{"token@example.com", "mail@example.com", "id@example.com"} {
		require.NoError(t, Db.SubscribeToNewsletter(email, "", "", NewsletterSourceForm))
	}

	require.NoError(t, Db.UnsubscribeNewsletterByToken(newsletterSubscriber(t, "token@example.com").Token))
	require.NoError(t, Db.UnsubscribeNewsletterByEmail("MAIL@example.com"))
	require.NoError(t, Db.UnsubscribeNewsletterByID(newsletterSubscriber(t, "id@example.com").ID))

	for _, email := range []string{"token@example.com", "mail@example.com", "id@example.com"} {
		sub := newsletterSubscriber(t, email)
		require.Equal(t, NewsletterUnsubscribed, sub.Status, email)
		require.NotNil(t, sub.UnsubscribedAt)
	}

	// Unsubscribing twice keeps the first date
	first := newsletterSubscriber(t, "token@example.com").UnsubscribedAt
	require.NoError(t, Db.UnsubscribeNewsletterByToken(newsletterSubscriber(t, "token@example.com").Token))
	require.True(t, first.Equal(*newsletterSubscriber(t, "token@example.com").UnsubscribedAt))
}

func TestListAndDeleteNewsletterSubscribers(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	empty, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{})
	require.NoError(t, err)
	require.Empty(t, empty.Subscribers)
	require.Equal(t, map[string]int{NewsletterPending: 0, NewsletterConfirmed: 0, NewsletterUnsubscribed: 0}, empty.Counts)

	require.NoError(t, Db.SubscribeToNewsletter("anna@example.com", "Anna", "Berger", NewsletterSourceForm))
	require.NoError(t, Db.SubscribeToNewsletter("bert@example.com", "Bert", "", NewsletterSourceForm))
	require.NoError(t, Db.SubscribeToNewsletter("cora@example.com", "", "", NewsletterSourceForm))
	_, err = Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "anna@example.com").Token)
	require.NoError(t, err)
	require.NoError(t, Db.UnsubscribeNewsletterByEmail("cora@example.com"))

	all, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{})
	require.NoError(t, err)
	require.Len(t, all.Subscribers, 3)
	require.Equal(t, map[string]int{NewsletterPending: 1, NewsletterConfirmed: 1, NewsletterUnsubscribed: 1}, all.Counts)
	require.Equal(t, "cora@example.com", all.Subscribers[0].Email, "most recently changed first")
	require.Equal(t, NewsletterUnsubscribeURL(newsletterSubscriber(t, "cora@example.com").Token), all.Subscribers[0].UnsubscribeURL)

	confirmed, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{Status: NewsletterConfirmed})
	require.NoError(t, err)
	require.Len(t, confirmed.Subscribers, 1)
	require.Equal(t, "anna@example.com", confirmed.Subscribers[0].Email)
	require.Equal(t, all.Counts, confirmed.Counts, "the counts ignore the filter")

	found, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{Search: " BERG "})
	require.NoError(t, err)
	require.Len(t, found.Subscribers, 1)
	require.Equal(t, "anna@example.com", found.Subscribers[0].Email)

	require.NoError(t, Db.UnsubscribeNewsletterByEmail("anna@example.com"))
	recent, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{})
	require.NoError(t, err)
	require.Equal(t, "anna@example.com", recent.Subscribers[0].Email, "an unsubscription moves the address to the top")

	require.NoError(t, Db.DeleteNewsletterSubscriber(found.Subscribers[0].ID))
	require.True(t, ent.IsNotFound(Db.DeleteNewsletterSubscriber(found.Subscribers[0].ID)))
	rest, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{})
	require.NoError(t, err)
	require.Len(t, rest.Subscribers, 2)
}

func TestResendNewsletterConfirmation(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	require.True(t, ent.IsNotFound(Db.ResendNewsletterConfirmation(999999)))

	require.NoError(t, Db.SubscribeToNewsletter("erneut@example.com", "", "", NewsletterSourceForm))
	sub := newsletterSubscriber(t, "erneut@example.com")
	setRequestedAt(t, sub.ID, time.Now().Add(-NewsletterConfirmationTTL-time.Hour))

	// The backoffice may resend right away, and the link works again
	require.NoError(t, Db.ResendNewsletterConfirmation(sub.ID))
	require.Equal(t, 2, confirmationMailCount(t))
	_, err := Db.ConfirmNewsletterSubscription(sub.Token)
	require.NoError(t, err)

	require.ErrorIs(t, Db.ResendNewsletterConfirmation(sub.ID), ErrNewsletterNotPending)
	require.Equal(t, 2, confirmationMailCount(t))
}

func TestPurgeUnconfirmedNewsletterSubscribers(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	for _, email := range []string{"alt@example.com", "neu@example.com", "bestaetigt@example.com"} {
		require.NoError(t, Db.SubscribeToNewsletter(email, "", "", NewsletterSourceForm))
	}
	_, err := Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "bestaetigt@example.com").Token)
	require.NoError(t, err)
	longAgo := time.Now().Add(-NewsletterPendingRetention - time.Hour)
	setRequestedAt(t, newsletterSubscriber(t, "alt@example.com").ID, longAgo)
	setRequestedAt(t, newsletterSubscriber(t, "bestaetigt@example.com").ID, longAgo)

	n, err := Db.PurgeUnconfirmedNewsletterSubscribers(time.Now().Add(-NewsletterPendingRetention))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	list, err := Db.ListNewsletterSubscribers(NewsletterSubscriberFilter{})
	require.NoError(t, err)
	require.Len(t, list.Subscribers, 2)
	for _, s := range list.Subscribers {
		require.NotEqual(t, "alt@example.com", s.Email)
	}
}

func TestNewsletterFreeIssueCandidates(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	for _, email := range []string{"offen@example.com", "bestaetigt@example.com", "abgemeldet@example.com", "beschenkt@example.com"} {
		require.NoError(t, Db.SubscribeToNewsletter(email, "", "", NewsletterSourceForm))
	}
	for _, email := range []string{"bestaetigt@example.com", "abgemeldet@example.com", "beschenkt@example.com"} {
		_, err := Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, email).Token)
		require.NoError(t, err)
	}
	require.NoError(t, Db.UnsubscribeNewsletterByEmail("abgemeldet@example.com"))
	// Taken over from before the double opt-in: confirmed, but without a confirmation date
	now := time.Now()
	_, err := Db.EntClient.NewsletterSubscriber.Create().
		SetEmail("altbestand@example.com").SetStatus(NewsletterConfirmed).SetToken("legacy-token").
		SetRequestedAt(now).SetCreatedAt(now).SetUpdatedAt(now).Save(context.Background())
	require.NoError(t, err)

	ok, err := Db.ClaimNewsletterFreeIssue(newsletterSubscriber(t, "beschenkt@example.com").ID, 7)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = Db.ClaimNewsletterFreeIssue(newsletterSubscriber(t, "beschenkt@example.com").ID, 8)
	require.NoError(t, err)
	require.False(t, ok, "a subscriber gets one free issue only")
	gifted := newsletterSubscriber(t, "beschenkt@example.com")
	require.Equal(t, 7, *gifted.FreeIssueItemID)
	require.NotNil(t, gifted.FreeIssueAt)

	candidates, err := Db.NewsletterFreeIssueCandidates()
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, "bestaetigt@example.com", candidates[0].Email)
}

func TestGrantNewsletterFreeIssue(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)
	accounts := newFakeVoucherAccounts()
	origAccounts := NewsletterAccounts
	t.Cleanup(func() { NewsletterAccounts = origAccounts })
	NewsletterAccounts = accounts
	require.NoError(t, Db.EntClient.Settings.Update().SetOnlinePaperUrl("https://zeitung.test").Exec(context.Background()))

	issue := Item{ID: 1, Name: "Ausgabe 600", Type: "online_issue", LicenseGroup: null.StringFrom("600")}
	sub := NewsletterSubscriber{ID: 1, Email: "geschenk@example.com", FirstName: "Gina", LastName: "Gast"}

	require.Equal(t, "https://zeitung.test", Db.GrantNewsletterFreeIssue(sub, issue, "600"))
	customer, err := Db.GetCustomerByEmail("geschenk@example.com")
	require.NoError(t, err)
	require.Equal(t, "kc-geschenk@example.com", customer.KeycloakID)
	require.Equal(t, []string{"600"}, customer.LicenseGroups)
	require.Equal(t, "Gina", customer.FirstName)
	require.Equal(t, []string{"600"}, accounts.licenseGroups["kc-geschenk@example.com"])
}

type failingAccounts struct{}

func (failingAccounts) GetOrCreateUser(string) (string, bool, error) {
	return "", false, errors.New("keycloak down")
}
func (failingAccounts) AssignGroup(string, string) error               { return errors.New("down") }
func (failingAccounts) AssignDigitalLicenseGroup(string, string) error { return errors.New("down") }

// Without an account the customer record still gets the license group, so it is granted on
// the next sync
func TestGrantNewsletterFreeIssueWithoutAccount(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)
	origAccounts := NewsletterAccounts
	t.Cleanup(func() { NewsletterAccounts = origAccounts })
	NewsletterAccounts = failingAccounts{}

	issue := Item{ID: 1, Name: "Ausgabe 601", Type: "online_issue", LicenseGroup: null.StringFrom("601")}
	Db.GrantNewsletterFreeIssue(NewsletterSubscriber{ID: 1, Email: "ohnekonto@example.com"}, issue, "601")
	customer, err := Db.GetCustomerByEmail("ohnekonto@example.com")
	require.NoError(t, err)
	require.Empty(t, customer.KeycloakID)
	require.Equal(t, []string{"601"}, customer.LicenseGroups)
}

func TestSetNewsletterSynced(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	_, err := Db.SetNewsletterSynced(nil, true)
	require.ErrorIs(t, err, ErrNewsletterNoSubscribers)

	for _, email := range []string{"anna@example.com", "bert@example.com", "cora@example.com"} {
		require.NoError(t, Db.SubscribeToNewsletter(email, "", "", NewsletterSourceForm))
	}
	_, err = Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "anna@example.com").Token)
	require.NoError(t, err)
	_, err = Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "cora@example.com").Token)
	require.NoError(t, err)
	require.NoError(t, Db.UnsubscribeNewsletterByEmail("cora@example.com"))
	anna, bert, cora := newsletterSubscriber(t, "anna@example.com"), newsletterSubscriber(t, "bert@example.com"), newsletterSubscriber(t, "cora@example.com")

	updated, err := Db.SetNewsletterSynced([]int{anna.ID, bert.ID, cora.ID, 999999}, true)
	require.NoError(t, err)
	require.Equal(t, 2, updated, "pending sign-ups and unknown IDs are left out")
	require.NotNil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt)
	require.Nil(t, newsletterSubscriber(t, "bert@example.com").SyncedAt)
	require.NotNil(t, newsletterSubscriber(t, "cora@example.com").SyncedAt)
	require.True(t, anna.UpdatedAt.Equal(newsletterSubscriber(t, "anna@example.com").UpdatedAt), "marking keeps the place in the list")

	updated, err = Db.SetNewsletterSynced([]int{cora.ID}, false)
	require.NoError(t, err)
	require.Equal(t, 1, updated)
	require.Nil(t, newsletterSubscriber(t, "cora@example.com").SyncedAt)
}

func TestNewsletterStatusChangesClearTheSyncedMark(t *testing.T) {
	require.NoError(t, Db.InitEmptyTestDb())
	stubNewsletterMails(t)

	require.NoError(t, Db.SubscribeToNewsletter("anna@example.com", "", "", NewsletterSourceForm))
	_, err := Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "anna@example.com").Token)
	require.NoError(t, err)
	id := newsletterSubscriber(t, "anna@example.com").ID
	mark := func() {
		t.Helper()
		_, err := Db.SetNewsletterSynced([]int{id}, true)
		require.NoError(t, err)
		require.NotNil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt)
	}

	mark()
	require.NoError(t, Db.UnsubscribeNewsletterByID(id))
	require.Nil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt, "an unsubscription has to be taken over again")

	mark()
	require.NoError(t, Db.UnsubscribeNewsletterByID(id))
	require.NotNil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt, "unsubscribing again changes nothing")

	require.NoError(t, Db.SubscribeToNewsletter("anna@example.com", "", "", NewsletterSourceForm))
	require.Nil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt, "a new sign-up starts over")
	_, err = Db.ConfirmNewsletterSubscription(newsletterSubscriber(t, "anna@example.com").Token)
	require.NoError(t, err)
	require.Nil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt)

	mark()
	require.NoError(t, Db.UnsubscribeNewsletterByToken(newsletterSubscriber(t, "anna@example.com").Token))
	require.Nil(t, newsletterSubscriber(t, "anna@example.com").SyncedAt)
}
