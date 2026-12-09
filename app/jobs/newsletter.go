package jobs

import (
	"time"

	"github.com/augustin-wien/augustina-backend/database"
)

// newsletterPurgeInterval is how often unconfirmed newsletter sign-ups are removed
const newsletterPurgeInterval = 24 * time.Hour

// StartNewsletterCleanup runs a background job that deletes newsletter sign-ups that were
// never confirmed within database.NewsletterPendingRetention
func StartNewsletterCleanup() {
	go func() {
		purgeUnconfirmedNewsletterSubscribers()
		ticker := time.NewTicker(newsletterPurgeInterval)
		for range ticker.C {
			purgeUnconfirmedNewsletterSubscribers()
		}
	}()
}

func purgeUnconfirmedNewsletterSubscribers() {
	n, err := database.Db.PurgeUnconfirmedNewsletterSubscribers(time.Now().Add(-database.NewsletterPendingRetention))
	if err != nil {
		log.Errorw("purgeUnconfirmedNewsletterSubscribers: failed", "error", err)
		return
	}
	if n > 0 {
		log.Infow("purgeUnconfirmedNewsletterSubscribers: removed unconfirmed sign-ups", "count", n)
	}
}
