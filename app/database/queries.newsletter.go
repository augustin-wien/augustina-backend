package database

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/ent"
	entsubscriber "github.com/augustin-wien/augustina-backend/ent/newslettersubscriber"
	"github.com/augustin-wien/augustina-backend/keycloak"
	"github.com/augustin-wien/augustina-backend/mailer"
)

// NewsletterAccounts is the account provider used to grant the free issue; replaced in tests
var NewsletterAccounts VoucherAccountProvider = &keycloak.KeycloakClient

// States of a newsletter subscriber
const (
	NewsletterPending      = "pending"
	NewsletterConfirmed    = "confirmed"
	NewsletterUnsubscribed = "unsubscribed"
)

// Sources of a newsletter sign-up
const (
	NewsletterSourceCheckout   = "checkout"
	NewsletterSourceForm       = "form"
	NewsletterSourceBackoffice = "backoffice"
)

// NewsletterConfirmationTTL is how long the link in the double opt-in mail can be used
const NewsletterConfirmationTTL = 14 * 24 * time.Hour

// NewsletterPendingRetention is how long an unconfirmed sign-up is kept before it is deleted
const NewsletterPendingRetention = 30 * 24 * time.Hour

// newsletterResendAfter keeps a repeated sign-up from sending the confirmation mail again
// right away, so the form cannot be used to flood an address with mails
const newsletterResendAfter = 10 * time.Minute

var (
	// ErrNewsletterInvalidEmail is returned for an address that cannot receive mails
	ErrNewsletterInvalidEmail = errors.New("invalid email address")
	// ErrNewsletterTokenInvalid is returned for a confirmation or unsubscribe link that matches no sign-up
	ErrNewsletterTokenInvalid = errors.New("invalid newsletter link")
	// ErrNewsletterTokenExpired is returned for a confirmation link older than NewsletterConfirmationTTL
	ErrNewsletterTokenExpired = errors.New("newsletter confirmation link expired")
	// ErrNewsletterNotPending is returned when a confirmation mail is requested for a settled sign-up
	ErrNewsletterNotPending = errors.New("newsletter subscription is not pending")
	// ErrNewsletterNoSubscribers is returned when subscribers are to be marked but none are given
	ErrNewsletterNoSubscribers = errors.New("no newsletter subscribers given")
)

// NewsletterSubscriber is a newsletter sign-up and its double opt-in state
type NewsletterSubscriber struct {
	ID              int
	Email           string
	FirstName       string
	LastName        string
	Status          string
	Source          string
	RequestedAt     time.Time
	ConfirmedAt     *time.Time
	UnsubscribedAt  *time.Time
	FreeIssueItemID *int
	FreeIssueAt     *time.Time
	SyncedAt        *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	UnsubscribeURL  string
	token           string
}

// NewsletterSubscriberFilter narrows down ListNewsletterSubscribers
type NewsletterSubscriberFilter struct {
	Status string
	Search string
}

// NewsletterSubscriberList holds the subscribers and the number of subscribers per status
type NewsletterSubscriberList struct {
	Subscribers []NewsletterSubscriber
	Counts      map[string]int
}

func convertNewsletterSubscriber(e *ent.NewsletterSubscriber) NewsletterSubscriber {
	return NewsletterSubscriber{
		ID:              e.ID,
		Email:           e.Email,
		FirstName:       e.Firstname,
		LastName:        e.Lastname,
		Status:          e.Status,
		Source:          e.Source,
		RequestedAt:     e.RequestedAt,
		ConfirmedAt:     e.ConfirmedAt,
		UnsubscribedAt:  e.UnsubscribedAt,
		FreeIssueItemID: e.FreeIssueItemID,
		FreeIssueAt:     e.FreeIssueAt,
		SyncedAt:        e.SyncedAt,
		CreatedAt:       e.CreatedAt,
		UpdatedAt:       e.UpdatedAt,
		UnsubscribeURL:  NewsletterUnsubscribeURL(e.Token),
		token:           e.Token,
	}
}

// NewsletterConfirmURL is the link of the double opt-in mail
func NewsletterConfirmURL(token string) string {
	return strings.TrimRight(config.Config.FrontendURL, "/") + "/newsletter/confirm?token=" + url.QueryEscape(token)
}

// NewsletterUnsubscribeURL is the link that unsubscribes without asking for the address
func NewsletterUnsubscribeURL(token string) string {
	return strings.TrimRight(config.Config.FrontendURL, "/") + "/newsletter/unsubscribe?token=" + url.QueryEscape(token)
}

// NormalizeNewsletterEmail returns the address in lower case, or ErrNewsletterInvalidEmail
func NormalizeNewsletterEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 254 {
		return "", ErrNewsletterInvalidEmail
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email[strings.LastIndex(email, "@")+1:], ".") {
		return "", ErrNewsletterInvalidEmail
	}
	return email, nil
}

func newNewsletterToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func truncateName(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 100 {
		return string(r[:100])
	}
	return s
}

// SubscribeToNewsletter records a sign-up and queues the double opt-in mail. A confirmed
// address stays as it is and gets no mail; a pending one gets the mail again at most every
// few minutes; an unsubscribed one starts over with a new link. The caller learns nothing
// about which case applied, so the public form does not reveal who is subscribed.
func (db *Database) SubscribeToNewsletter(email, firstName, lastName, source string) error {
	_, err := db.subscribeToNewsletter(email, firstName, lastName, source)
	return err
}

// subscribeToNewsletter is SubscribeToNewsletter, reporting whether a mail was queued
func (db *Database) subscribeToNewsletter(email, firstName, lastName, source string) (mailed bool, err error) {
	email, err = NormalizeNewsletterEmail(email)
	if err != nil {
		return false, err
	}
	firstName, lastName = truncateName(firstName), truncateName(lastName)
	ctx := context.Background()
	now := time.Now()

	existing, err := db.EntClient.NewsletterSubscriber.Query().Where(entsubscriber.Email(email)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return false, err
	}

	var sub *ent.NewsletterSubscriber
	switch {
	case existing == nil:
		token, tokenErr := newNewsletterToken()
		if tokenErr != nil {
			return false, tokenErr
		}
		sub, err = db.EntClient.NewsletterSubscriber.Create().
			SetEmail(email).
			SetFirstname(firstName).
			SetLastname(lastName).
			SetStatus(NewsletterPending).
			SetSource(source).
			SetToken(token).
			SetRequestedAt(now).
			SetCreatedAt(now).
			SetUpdatedAt(now).
			Save(ctx)
		if ent.IsConstraintError(err) {
			// Signed up twice at the same moment: the other request sends the mail
			return false, nil
		}
		if err != nil {
			return false, err
		}

	case existing.Status == NewsletterConfirmed:
		return false, nil

	case existing.Status == NewsletterPending:
		if now.Sub(existing.RequestedAt) < newsletterResendAfter {
			return false, nil
		}
		update := existing.Update().SetRequestedAt(now).SetUpdatedAt(now)
		if firstName != "" || lastName != "" {
			update.SetFirstname(firstName).SetLastname(lastName)
		}
		sub, err = update.Save(ctx)
		if err != nil {
			return false, err
		}

	default:
		token, tokenErr := newNewsletterToken()
		if tokenErr != nil {
			return false, tokenErr
		}
		update := existing.Update().
			SetStatus(NewsletterPending).
			SetSource(source).
			SetToken(token).
			SetRequestedAt(now).
			ClearConfirmedAt().
			ClearUnsubscribedAt().
			ClearSyncedAt().
			SetUpdatedAt(now)
		if firstName != "" || lastName != "" {
			update.SetFirstname(firstName).SetLastname(lastName)
		}
		sub, err = update.Save(ctx)
		if err != nil {
			return false, err
		}
	}

	if err = db.queueNewsletterConfirmationMail(convertNewsletterSubscriber(sub)); err != nil {
		return false, err
	}
	return true, nil
}

// queueNewsletterConfirmationMail queues the double opt-in mail of a pending sign-up
func (db *Database) queueNewsletterConfirmationMail(sub NewsletterSubscriber) error {
	data := map[string]interface{}{
		"EMAIL":          sub.Email,
		"FirstName":      sub.FirstName,
		"ConfirmURL":     NewsletterConfirmURL(sub.token),
		"UnsubscribeURL": sub.UnsubscribeURL,
	}
	m, err := BuildEmailRequestFromTemplate("newsletterConfirmation", []string{sub.Email}, data)
	if err != nil {
		log.Error("queueNewsletterConfirmationMail: template failed, sending the fallback: ", err)
		m, err = mailer.NewRequest([]string{sub.Email}, "Bitte bestätige deine Newsletter-Anmeldung",
			"<p>Hallo!</p><p>Bitte bestätige deine Anmeldung zu unserem Newsletter:</p>"+
				"<p><a href=\""+data["ConfirmURL"].(string)+"\">Anmeldung bestätigen</a></p>"+
				"<p>Wenn du dich nicht angemeldet hast, kannst du diese Mail ignorieren.</p>")
		if err != nil {
			return err
		}
	}
	_, err = db.QueueMail(m, MailMeta{Kind: MailKindNewsletterConfirm})
	return err
}

// ConfirmNewsletterSubscription confirms the sign-up the link belongs to. Confirming twice
// is fine; a link of an unsubscribed address no longer works.
func (db *Database) ConfirmNewsletterSubscription(token string) (NewsletterSubscriber, error) {
	ctx := context.Background()
	sub, err := db.subscriberByToken(ctx, token)
	if err != nil {
		return NewsletterSubscriber{}, err
	}
	switch sub.Status {
	case NewsletterConfirmed:
		return convertNewsletterSubscriber(sub), nil
	case NewsletterPending:
		if time.Since(sub.RequestedAt) > NewsletterConfirmationTTL {
			return NewsletterSubscriber{}, ErrNewsletterTokenExpired
		}
	default:
		return NewsletterSubscriber{}, ErrNewsletterTokenInvalid
	}
	now := time.Now()
	updated, err := sub.Update().
		SetStatus(NewsletterConfirmed).
		SetConfirmedAt(now).
		ClearSyncedAt().
		SetUpdatedAt(now).
		Save(ctx)
	if err != nil {
		return NewsletterSubscriber{}, err
	}
	return convertNewsletterSubscriber(updated), nil
}

func (db *Database) subscriberByToken(ctx context.Context, token string) (*ent.NewsletterSubscriber, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrNewsletterTokenInvalid
	}
	sub, err := db.EntClient.NewsletterSubscriber.Query().Where(entsubscriber.Token(token)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNewsletterTokenInvalid
	}
	return sub, err
}

func (db *Database) unsubscribe(ctx context.Context, sub *ent.NewsletterSubscriber) error {
	if sub.Status == NewsletterUnsubscribed {
		return nil
	}
	now := time.Now()
	return sub.Update().
		SetStatus(NewsletterUnsubscribed).
		SetUnsubscribedAt(now).
		ClearSyncedAt().
		SetUpdatedAt(now).
		Exec(ctx)
}

// UnsubscribeNewsletterByToken unsubscribes the address the link belongs to
func (db *Database) UnsubscribeNewsletterByToken(token string) error {
	ctx := context.Background()
	sub, err := db.subscriberByToken(ctx, token)
	if err != nil {
		return err
	}
	return db.unsubscribe(ctx, sub)
}

// UnsubscribeNewsletterByEmail unsubscribes the address if it is signed up. An unknown
// address is no error, so the unsubscribe page does not reveal who is subscribed.
func (db *Database) UnsubscribeNewsletterByEmail(email string) error {
	email, err := NormalizeNewsletterEmail(email)
	if err != nil {
		return err
	}
	ctx := context.Background()
	sub, err := db.EntClient.NewsletterSubscriber.Query().Where(entsubscriber.Email(email)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return db.unsubscribe(ctx, sub)
}

// UnsubscribeNewsletterByID unsubscribes a subscriber from the backoffice
func (db *Database) UnsubscribeNewsletterByID(id int) error {
	ctx := context.Background()
	sub, err := db.EntClient.NewsletterSubscriber.Get(ctx, id)
	if err != nil {
		return err
	}
	return db.unsubscribe(ctx, sub)
}

// ListNewsletterSubscribers returns the subscribers, most recently changed first, and the number per status
func (db *Database) ListNewsletterSubscribers(f NewsletterSubscriberFilter) (NewsletterSubscriberList, error) {
	ctx := context.Background()
	list := NewsletterSubscriberList{Subscribers: []NewsletterSubscriber{}, Counts: map[string]int{
		NewsletterPending: 0, NewsletterConfirmed: 0, NewsletterUnsubscribed: 0,
	}}

	var counts []struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	if err := db.EntClient.NewsletterSubscriber.Query().
		GroupBy(entsubscriber.FieldStatus).
		Aggregate(ent.Count()).
		Scan(ctx, &counts); err != nil {
		return list, err
	}
	for _, c := range counts {
		list.Counts[c.Status] = c.Count
	}

	q := db.EntClient.NewsletterSubscriber.Query()
	if f.Status != "" {
		q = q.Where(entsubscriber.Status(f.Status))
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		q = q.Where(entsubscriber.Or(
			entsubscriber.EmailContainsFold(s),
			entsubscriber.FirstnameContainsFold(s),
			entsubscriber.LastnameContainsFold(s),
		))
	}
	subs, err := q.Order(ent.Desc(entsubscriber.FieldUpdatedAt), ent.Desc(entsubscriber.FieldID)).All(ctx)
	if err != nil {
		return list, err
	}
	for _, s := range subs {
		list.Subscribers = append(list.Subscribers, convertNewsletterSubscriber(s))
	}
	return list, nil
}

// MaxNewsletterSyncBatch is the most subscribers marked in one request
const MaxNewsletterSyncBatch = 10000

// SetNewsletterSynced marks the subscribers as taken over into another tool, or removes the
// mark. Pending sign-ups have nothing to take over and are left out. The change does not
// count as a change of the subscriber, so the order of the list stays the same.
func (db *Database) SetNewsletterSynced(ids []int, synced bool) (int, error) {
	if len(ids) == 0 {
		return 0, ErrNewsletterNoSubscribers
	}
	update := db.EntClient.NewsletterSubscriber.Update().
		Where(entsubscriber.IDIn(ids...), entsubscriber.StatusNEQ(NewsletterPending))
	if synced {
		update.SetSyncedAt(time.Now())
	} else {
		update.ClearSyncedAt()
	}
	return update.Save(context.Background())
}

// DeleteNewsletterSubscriber removes a sign-up completely
func (db *Database) DeleteNewsletterSubscriber(id int) error {
	return db.EntClient.NewsletterSubscriber.DeleteOneID(id).Exec(context.Background())
}

// ResendNewsletterConfirmation sends the double opt-in mail of a pending sign-up again,
// with the confirmation period restarted
func (db *Database) ResendNewsletterConfirmation(id int) error {
	ctx := context.Background()
	sub, err := db.EntClient.NewsletterSubscriber.Get(ctx, id)
	if err != nil {
		return err
	}
	if sub.Status != NewsletterPending {
		return ErrNewsletterNotPending
	}
	now := time.Now()
	sub, err = sub.Update().SetRequestedAt(now).SetUpdatedAt(now).Save(ctx)
	if err != nil {
		return err
	}
	return db.queueNewsletterConfirmationMail(convertNewsletterSubscriber(sub))
}

// PurgeUnconfirmedNewsletterSubscribers deletes sign-ups that were never confirmed and
// were last requested before the given time
func (db *Database) PurgeUnconfirmedNewsletterSubscribers(before time.Time) (int, error) {
	return db.EntClient.NewsletterSubscriber.Delete().
		Where(entsubscriber.Status(NewsletterPending), entsubscriber.RequestedAtLT(before)).
		Exec(context.Background())
}

// NewsletterFreeIssueCandidates returns the confirmed subscribers who have not had a free
// issue yet. Subscribers taken over from before the double opt-in, without a confirmation
// date, are left out.
func (db *Database) NewsletterFreeIssueCandidates() ([]NewsletterSubscriber, error) {
	subs, err := db.EntClient.NewsletterSubscriber.Query().
		Where(
			entsubscriber.Status(NewsletterConfirmed),
			entsubscriber.ConfirmedAtNotNil(),
			entsubscriber.FreeIssueItemIDIsNil(),
		).
		Order(ent.Asc(entsubscriber.FieldID)).
		All(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]NewsletterSubscriber, 0, len(subs))
	for _, s := range subs {
		out = append(out, convertNewsletterSubscriber(s))
	}
	return out, nil
}

// ClaimNewsletterFreeIssue records that the subscriber gets the item as their free issue.
// It reports false if the subscriber already had one, e.g. because the issue was sent twice
// at the same time.
func (db *Database) ClaimNewsletterFreeIssue(subscriberID, itemID int) (bool, error) {
	now := time.Now()
	n, err := db.EntClient.NewsletterSubscriber.Update().
		Where(entsubscriber.ID(subscriberID), entsubscriber.FreeIssueItemIDIsNil()).
		SetFreeIssueItemID(itemID).
		SetFreeIssueAt(now).
		SetUpdatedAt(now).
		Save(context.Background())
	return n > 0, err
}

// GrantNewsletterFreeIssue gives the subscriber access to the online issue the way buying it
// does, and returns the link for the mail: a WordPress login link when set up, otherwise the
// online paper
func (db *Database) GrantNewsletterFreeIssue(sub NewsletterSubscriber, issue Item, licenseGroup string) string {
	userID, _, err := NewsletterAccounts.GetOrCreateUser(sub.Email)
	if err != nil {
		log.Error("GrantNewsletterFreeIssue: failed to create account for subscriber ", sub.ID, ": ", err)
	}
	if userID != "" {
		if err = NewsletterAccounts.AssignGroup(userID, "customer"); err != nil {
			log.Error("GrantNewsletterFreeIssue: failed to assign customer group to subscriber ", sub.ID, ": ", err)
		}
		if err = NewsletterAccounts.AssignDigitalLicenseGroup(userID, licenseGroup); err != nil {
			log.Error("GrantNewsletterFreeIssue: failed to assign license group to subscriber ", sub.ID, ": ", err)
		}
	}
	customer, err := db.GetOrCreateCustomerByEmail(sub.Email, userID)
	if err != nil {
		log.Error("GrantNewsletterFreeIssue: failed to get/create customer for subscriber ", sub.ID, ": ", err)
	} else {
		if customer.FirstName == "" && customer.LastName == "" && (sub.FirstName != "" || sub.LastName != "") {
			if err = db.EntClient.Customer.UpdateOneID(customer.ID).
				SetFirstname(sub.FirstName).
				SetLastname(sub.LastName).
				Exec(context.Background()); err != nil {
				log.Error("GrantNewsletterFreeIssue: failed to set the name of customer ", customer.ID, ": ", err)
			}
		}
		if _, err = db.AddLicenseGroupToCustomer(customer.ID, licenseGroup); err != nil {
			log.Error("GrantNewsletterFreeIssue: failed to add license group to customer ", customer.ID, ": ", err)
		}
	}
	if inviteURL := db.CreateWordPressInvite(sub.Email, issue); inviteURL != "" {
		return inviteURL
	}
	return config.Config.OnlinePaperUrl
}
