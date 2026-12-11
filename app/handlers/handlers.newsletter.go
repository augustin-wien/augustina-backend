package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/augustin-wien/augustina-backend/captcha"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/go-chi/chi/v5"
)

var errNewsletterDisabled = errors.New("newsletter is not enabled")

type newsletterSubscribeRequest struct {
	Email     string
	FirstName string
	LastName  string
	// Payload of the ALTCHA widget
	Captcha string
}

type newsletterTokenRequest struct {
	Token string
}

type newsletterUnsubscribeRequest struct {
	// Token from the unsubscribe link; without it Email and Captcha are needed
	Token   string
	Email   string
	Captcha string
}

type newsletterAdminCreateRequest struct {
	Email     string
	FirstName string
	LastName  string
}

// NewsletterOKResponse is the answer of the public newsletter endpoints. It is the same
// whether an address was signed up before or not.
type NewsletterOKResponse struct {
	OK bool
}

// requireNewsletterEnabled answers 404 while the newsletter is switched off in the settings
func requireNewsletterEnabled(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		settings, err := database.Db.GetSettings()
		if err != nil {
			log.Error("requireNewsletterEnabled: ", err)
			utils.ErrorJSON(w, errors.New("settings unavailable"), http.StatusInternalServerError)
			return
		}
		if settings == nil || !settings.NewsletterEnabled {
			utils.ErrorJSON(w, errNewsletterDisabled, http.StatusNotFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newsletterErrorStatus(err error) int {
	switch {
	case errors.Is(err, database.ErrNewsletterInvalidEmail),
		errors.Is(err, database.ErrNewsletterNoSubscribers),
		errors.Is(err, captcha.ErrInvalid),
		errors.Is(err, captcha.ErrReused):
		return http.StatusBadRequest
	case errors.Is(err, database.ErrNewsletterTokenInvalid), ent.IsNotFound(err):
		return http.StatusNotFound
	case errors.Is(err, database.ErrNewsletterTokenExpired):
		return http.StatusGone
	case errors.Is(err, database.ErrNewsletterNotPending):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func newsletterError(w http.ResponseWriter, where string, err error) {
	status := newsletterErrorStatus(err)
	if status == http.StatusInternalServerError {
		log.Error(where+": ", err)
		err = errors.New("internal server error")
	}
	utils.ErrorJSON(w, err, status)
}

// GetNewsletterCaptcha godoc
//
//	@Summary		Get a captcha challenge
//	@Description	Returns an ALTCHA proof-of-work challenge for the newsletter forms
//	@Tags			Newsletter
//	@Produce		json
//	@Success		200
//	@Router			/newsletter/captcha/ [get]
func GetNewsletterCaptcha(w http.ResponseWriter, r *http.Request) {
	challenge, err := captcha.NewChallenge()
	if err != nil {
		newsletterError(w, "GetNewsletterCaptcha", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, nil, challenge)
}

// SubscribeNewsletter godoc
//
//	@Summary		Sign up for the newsletter
//	@Description	Sends a mail with a confirmation link (double opt-in). The answer does not tell whether the address was signed up before.
//	@Tags			Newsletter
//	@Accept			json
//	@Produce		json
//	@Param			data body newsletterSubscribeRequest true "Address, name and captcha"
//	@Success		200	{object}	NewsletterOKResponse
//	@Router			/newsletter/subscribe/ [post]
func SubscribeNewsletter(w http.ResponseWriter, r *http.Request) {
	var req newsletterSubscribeRequest
	if err := utils.ReadJSON(w, r, &req); err != nil {
		utils.ErrorJSON(w, err, http.StatusBadRequest)
		return
	}
	if _, err := database.NormalizeNewsletterEmail(req.Email); err != nil {
		newsletterError(w, "SubscribeNewsletter", err)
		return
	}
	if len(req.FirstName) > 100 || len(req.LastName) > 100 {
		utils.ErrorJSON(w, errors.New("name is too long"), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.FirstName) == "" || strings.TrimSpace(req.LastName) == "" {
		utils.ErrorJSON(w, errors.New("first and last name are required"), http.StatusBadRequest)
		return
	}
	if err := captcha.Verify(req.Captcha); err != nil {
		newsletterError(w, "SubscribeNewsletter", err)
		return
	}
	if err := database.Db.SubscribeToNewsletter(req.Email, req.FirstName, req.LastName, database.NewsletterSourceForm); err != nil {
		newsletterError(w, "SubscribeNewsletter", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

// ConfirmNewsletter godoc
//
//	@Summary		Confirm a newsletter sign-up
//	@Description	Confirms the sign-up with the token from the double opt-in mail
//	@Tags			Newsletter
//	@Accept			json
//	@Produce		json
//	@Param			data body newsletterTokenRequest true "Token from the mail"
//	@Success		200	{object}	NewsletterOKResponse
//	@Failure		404	"unknown link"
//	@Failure		410	"link expired"
//	@Router			/newsletter/confirm/ [post]
func ConfirmNewsletter(w http.ResponseWriter, r *http.Request) {
	var req newsletterTokenRequest
	if err := utils.ReadJSON(w, r, &req); err != nil {
		utils.ErrorJSON(w, err, http.StatusBadRequest)
		return
	}
	if _, err := database.Db.ConfirmNewsletterSubscription(req.Token); err != nil {
		newsletterError(w, "ConfirmNewsletter", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

// UnsubscribeNewsletter godoc
//
//	@Summary		Unsubscribe from the newsletter
//	@Description	With the token of the unsubscribe link, or with the address and a captcha. An unknown address is no error.
//	@Tags			Newsletter
//	@Accept			json
//	@Produce		json
//	@Param			data body newsletterUnsubscribeRequest true "Token, or address and captcha"
//	@Success		200	{object}	NewsletterOKResponse
//	@Failure		404	"unknown link"
//	@Router			/newsletter/unsubscribe/ [post]
func UnsubscribeNewsletter(w http.ResponseWriter, r *http.Request) {
	var req newsletterUnsubscribeRequest
	if err := utils.ReadJSON(w, r, &req); err != nil {
		utils.ErrorJSON(w, err, http.StatusBadRequest)
		return
	}
	var err error
	if strings.TrimSpace(req.Token) != "" {
		err = database.Db.UnsubscribeNewsletterByToken(req.Token)
	} else {
		if _, err = database.NormalizeNewsletterEmail(req.Email); err == nil {
			if err = captcha.Verify(req.Captcha); err == nil {
				err = database.Db.UnsubscribeNewsletterByEmail(req.Email)
			}
		}
	}
	if err != nil {
		newsletterError(w, "UnsubscribeNewsletter", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

// ListNewsletterSubscribers godoc
//
//	@Summary		List newsletter subscribers
//	@Tags			Newsletter
//	@Produce		json
//	@Param			status	query	string	false	"pending, confirmed or unsubscribed"
//	@Param			search	query	string	false	"Part of the address or name"
//	@Success		200	{object}	database.NewsletterSubscriberList
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/ [get]
func ListNewsletterSubscribers(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	switch status {
	case "", database.NewsletterPending, database.NewsletterConfirmed, database.NewsletterUnsubscribed:
	default:
		utils.ErrorJSON(w, errors.New("invalid status"), http.StatusBadRequest)
		return
	}
	list, err := database.Db.ListNewsletterSubscribers(database.NewsletterSubscriberFilter{
		Status: status,
		Search: r.URL.Query().Get("search"),
	})
	if err != nil {
		newsletterError(w, "ListNewsletterSubscribers", err)
		return
	}
	respond(w, nil, list)
}

// CreateNewsletterSubscriber godoc
//
//	@Summary		Sign up an address from the backoffice
//	@Description	Sends the double opt-in mail like the public form does; the address only counts once it is confirmed
//	@Tags			Newsletter
//	@Accept			json
//	@Produce		json
//	@Param			data body newsletterAdminCreateRequest true "Address and optional name"
//	@Success		200	{object}	NewsletterOKResponse
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/ [post]
func CreateNewsletterSubscriber(w http.ResponseWriter, r *http.Request) {
	var req newsletterAdminCreateRequest
	if err := utils.ReadJSON(w, r, &req); err != nil {
		utils.ErrorJSON(w, err, http.StatusBadRequest)
		return
	}
	if len(req.FirstName) > 100 || len(req.LastName) > 100 {
		utils.ErrorJSON(w, errors.New("name is too long"), http.StatusBadRequest)
		return
	}
	if err := database.Db.SubscribeToNewsletter(req.Email, req.FirstName, req.LastName, database.NewsletterSourceBackoffice); err != nil {
		newsletterError(w, "CreateNewsletterSubscriber", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

func newsletterSubscriberID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		utils.ErrorJSON(w, errors.New("invalid subscriber id"), http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// DeleteNewsletterSubscriber godoc
//
//	@Summary		Delete a newsletter subscriber
//	@Tags			Newsletter
//	@Param			id	path	int	true	"Subscriber ID"
//	@Success		200	{object}	NewsletterOKResponse
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/{id}/ [delete]
func DeleteNewsletterSubscriber(w http.ResponseWriter, r *http.Request) {
	id, ok := newsletterSubscriberID(w, r)
	if !ok {
		return
	}
	if err := database.Db.DeleteNewsletterSubscriber(id); err != nil {
		newsletterError(w, "DeleteNewsletterSubscriber", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

// UnsubscribeNewsletterSubscriber godoc
//
//	@Summary		Unsubscribe a newsletter subscriber from the backoffice
//	@Tags			Newsletter
//	@Param			id	path	int	true	"Subscriber ID"
//	@Success		200	{object}	NewsletterOKResponse
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/{id}/unsubscribe/ [post]
func UnsubscribeNewsletterSubscriber(w http.ResponseWriter, r *http.Request) {
	id, ok := newsletterSubscriberID(w, r)
	if !ok {
		return
	}
	if err := database.Db.UnsubscribeNewsletterByID(id); err != nil {
		newsletterError(w, "UnsubscribeNewsletterSubscriber", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

// ResendNewsletterConfirmation godoc
//
//	@Summary		Send the confirmation mail again
//	@Description	Only for a sign-up that is not confirmed yet; the confirmation period starts again
//	@Tags			Newsletter
//	@Param			id	path	int	true	"Subscriber ID"
//	@Success		200	{object}	NewsletterOKResponse
//	@Failure		409	"not pending"
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/{id}/resend/ [post]
func ResendNewsletterConfirmation(w http.ResponseWriter, r *http.Request) {
	id, ok := newsletterSubscriberID(w, r)
	if !ok {
		return
	}
	if err := database.Db.ResendNewsletterConfirmation(id); err != nil {
		newsletterError(w, "ResendNewsletterConfirmation", err)
		return
	}
	respond(w, nil, NewsletterOKResponse{OK: true})
}

type newsletterSyncedRequest struct {
	IDs    []int
	Synced bool
}

// NewsletterSyncedResponse tells how many subscribers were marked
type NewsletterSyncedResponse struct {
	Updated int
}

// SetNewsletterSynced godoc
//
//	@Summary		Mark subscribers as taken over into another tool
//	@Description	Sets or removes the mark; pending sign-ups are left out. A confirmation or unsubscription removes the mark again.
//	@Tags			Newsletter
//	@Accept			json
//	@Produce		json
//	@Param			data body newsletterSyncedRequest true "Subscriber IDs and whether they are synced"
//	@Success		200	{object}	NewsletterSyncedResponse
//	@Security		KeycloakAuth
//	@Router			/newsletter/subscribers/synced/ [put]
func SetNewsletterSynced(w http.ResponseWriter, r *http.Request) {
	var req newsletterSyncedRequest
	if err := utils.ReadJSON(w, r, &req); err != nil {
		utils.ErrorJSON(w, err, http.StatusBadRequest)
		return
	}
	if len(req.IDs) > database.MaxNewsletterSyncBatch {
		utils.ErrorJSON(w, errors.New("too many subscribers"), http.StatusBadRequest)
		return
	}
	updated, err := database.Db.SetNewsletterSynced(req.IDs, req.Synced)
	if err != nil {
		newsletterError(w, "SetNewsletterSynced", err)
		return
	}
	respond(w, nil, NewsletterSyncedResponse{Updated: updated})
}
