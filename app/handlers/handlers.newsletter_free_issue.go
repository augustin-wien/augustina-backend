package handlers

import (
	"fmt"
	"strings"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/mailer"
)

// claimNewsletterFreeIssues returns the confirmed newsletter subscribers who get the issue
// for free, with the issue already recorded as their free one, when the setting is on.
// Abonnents are left out; they get the issue anyway.
func claimNewsletterFreeIssues(issue database.Item, abonnents []string) ([]database.NewsletterSubscriber, error) {
	settings, err := database.Db.GetSettings()
	if err != nil {
		return nil, err
	}
	if settings == nil || !settings.NewsletterEnabled || !settings.NewsletterFreeIssueEnabled {
		return nil, nil
	}
	isAbonnent := make(map[string]bool, len(abonnents))
	for _, a := range abonnents {
		isAbonnent[strings.ToLower(strings.TrimSpace(a))] = true
	}
	candidates, err := database.Db.NewsletterFreeIssueCandidates()
	if err != nil {
		return nil, err
	}
	claimed := make([]database.NewsletterSubscriber, 0, len(candidates))
	for _, sub := range candidates {
		if isAbonnent[sub.Email] {
			continue
		}
		ok, claimErr := database.Db.ClaimNewsletterFreeIssue(sub.ID, issue.ID)
		if claimErr != nil {
			return claimed, claimErr
		}
		if ok {
			claimed = append(claimed, sub)
		}
	}
	return claimed, nil
}

// sendNewsletterFreeIssues grants the online issue to the subscribers and queues a mail for each
func sendNewsletterFreeIssues(issue database.Item, licenseGroup, issueImageURL string, subs []database.NewsletterSubscriber) {
	if len(subs) == 0 {
		return
	}
	pdfID, pdfItemID, isPDF := resolveOnlineIssuePDF(issue)
	failed := 0
	for _, sub := range subs {
		var issueURL string
		if isPDF {
			pdfDownload, err := database.Db.CreatePDFDownloadForItem(pdfID, pdfItemID)
			if err != nil {
				log.Error("sendNewsletterFreeIssues: failed to create pdf download: ", err)
				issueURL = config.Config.OnlinePaperUrl
			} else {
				issueURL = config.Config.FrontendURL + "/pdf/" + pdfDownload.LinkID
			}
		} else {
			issueURL = database.Db.GrantNewsletterFreeIssue(sub, issue, licenseGroup)
		}

		data := map[string]interface{}{
			"IssueName":      issue.Name,
			"ImageURL":       issueImageURL,
			"URL":            issueURL,
			"FirstName":      sub.FirstName,
			"UnsubscribeURL": sub.UnsubscribeURL,
		}
		mailReq, err := database.BuildEmailRequestFromTemplate("newsletterFreeIssue", []string{sub.Email}, data)
		if err != nil {
			body := fmt.Sprintf(
				"<p>Als Dankeschön für deine Newsletter-Anmeldung schenken wir dir die aktuelle Online-Ausgabe: <strong>%s</strong></p><p><a href=\"%s\">Jetzt lesen</a></p><p style=\"font-size:small\"><a href=\"%s\">Vom Newsletter abmelden</a></p>",
				issue.Name, issueURL, sub.UnsubscribeURL,
			)
			mailReq, err = mailer.NewRequest([]string{sub.Email}, "Deine Gratis-Ausgabe: "+issue.Name, body)
			if err != nil {
				log.Error("sendNewsletterFreeIssues: failed to build fallback mail: ", err)
				failed++
				continue
			}
		}
		if _, err = database.Db.QueueMail(mailReq, database.MailMeta{Kind: database.MailKindNewsletterFreeIssue, ItemID: issue.ID}); err != nil {
			log.Error("sendNewsletterFreeIssues: queueing failed: ", err)
			failed++
		}
	}
	log.Infof("sendNewsletterFreeIssues: online issue %d queued for %d of %d newsletter subscribers", issue.ID, len(subs)-failed, len(subs))
}
