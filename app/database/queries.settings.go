package database

import (
	"context"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/ent"
	entdbsettings "github.com/augustin-wien/augustina-backend/ent/dbsettings"
	entsettings "github.com/augustin-wien/augustina-backend/ent/settings"
)

// Settings (singleton) -------------------------------------------------------

// InitiateSettings creates default settings if they don't exist
func (db *Database) InitiateSettings() (err error) {
	// Attempt to create. If ID 1 exists, it will fail (unique constraint).
	// Since we don't have OnConflict easy access without custom dialect/features,
	// checking existence is safer migration.
	exists, err := db.EntClient.Settings.Query().Where(entsettings.ID(1)).Exist(context.Background())
	if err != nil {
		log.Error("InitiateSettings: ", err)
		return err
	}
	if !exists {
		_, err = db.EntClient.Settings.Create().SetID(1).Save(context.Background())
		if err != nil {
			log.Error("InitiateSettings: ", err)
			return err
		}
	}
	return nil
}

// GetSettings returns the settings from the database
func (db *Database) GetSettings() (*ent.Settings, error) {
	s, err := db.EntClient.Settings.Query().WithMainItem().Only(context.Background())
	if err != nil {
		log.Error("GetSettings: ", err)
		return nil, err
	}
	// OnlinePaperUrl is admin-editable (tenant-specific), but the handful of call sites that
	// need it (mailer, keycloak's password-reset redirect) live in packages that would create
	// an import cycle if they queried the DB directly - config.Config is the shared read point
	// they already use, so mirror the DB value into it here on every read.
	config.Config.OnlinePaperUrl = s.OnlinePaperUrl
	config.Config.MailSenderName = s.MailSenderName
	config.Config.OdooWebhookURL = s.OdooWebhookURL
	config.Config.OdooWebhookToken = s.OdooWebhookToken
	config.Config.OdooDBFilter = s.OdooDBFilter
	return s, err
}

// BackfillOnlinePaperUrl copies the legacy ONLINE_PAPER_URL env value into the
// OnlinePaperUrl setting if that setting is still empty. Migration 053 added the column
// with an empty default, so without this every already-deployed tenant lost its URL on
// upgrade and the digital-licence/welcome mails rendered their links as href="". Only
// fills an empty value, so it never overrides what an admin set in the backoffice.
func (db *Database) BackfillOnlinePaperUrl(legacyValue string) error {
	if legacyValue == "" {
		return nil
	}
	n, err := db.EntClient.Settings.Update().
		Where(entsettings.OnlinePaperUrl("")).
		SetOnlinePaperUrl(legacyValue).
		Save(context.Background())
	if err != nil {
		log.Error("BackfillOnlinePaperUrl: ", err)
		return err
	}
	if n > 0 {
		log.Info("BackfillOnlinePaperUrl: copied ONLINE_PAPER_URL into settings: ", legacyValue)
	}
	return nil
}

// BackfillOdooWebhook copies the legacy ODOO_WEBHOOK_URL / ODOO_WEBHOOK_TOKEN env values into
// the settings while the Odoo URL there is still empty, so tenants that configured Odoo through
// the environment keep sending orders after the upgrade. It never overrides the backoffice.
func (db *Database) BackfillOdooWebhook(legacyURL, legacyToken string) error {
	if legacyURL == "" {
		return nil
	}
	n, err := db.EntClient.Settings.Update().
		Where(entsettings.OdooWebhookURL("")).
		SetOdooWebhookURL(legacyURL).
		SetOdooWebhookToken(legacyToken).
		Save(context.Background())
	if err != nil {
		log.Error("BackfillOdooWebhook: ", err)
		return err
	}
	if n > 0 {
		log.Info("BackfillOdooWebhook: copied ODOO_WEBHOOK_URL into settings: ", legacyURL)
	}
	return nil
}

// UpdateSettings updates the settings in the database
func (db *Database) UpdateSettings(settings *ent.Settings) (err error) {

	tx, err := db.EntClient.Tx(context.Background())
	if err != nil {
		log.Error("UpdateSettings failed to start tx: ", err)
		return err
	}
	defer func() {
		if err != nil {
			if rbErr := tx.Rollback(); rbErr != nil {
				log.Error("UpdateSettings: rollback failed: ", rbErr)
			}
		}
	}()

	log.Debug("UpdateSettings: ", settings.UseTipInsteadOfDonation)

	// Prepare update builder
	update := tx.Settings.UpdateOneID(1).
		SetAGBUrl(settings.AGBUrl).
		SetColor(settings.Color).
		SetFontColor(settings.FontColor).
		SetLogo(settings.Logo).
		SetMaxOrderAmount(settings.MaxOrderAmount).
		SetOrgaCoversTransactionCosts(settings.OrgaCoversTransactionCosts).
		SetWebshopIsClosed(settings.WebshopIsClosed).
		SetVendorNotFoundHelpUrl(settings.VendorNotFoundHelpUrl).
		SetMaintainanceModeHelpUrl(settings.MaintainanceModeHelpUrl).
		SetVendorEmailPostfix(settings.VendorEmailPostfix).
		SetNewspaperName(settings.NewspaperName).
		SetQRCodeUrl(settings.QRCodeUrl).
		SetQRCodeLogoImgUrl(settings.QRCodeLogoImgUrl).
		SetMapCenterLat(settings.MapCenterLat).
		SetMapCenterLong(settings.MapCenterLong).
		SetUseVendorLicenseIdInShop(settings.UseVendorLicenseIdInShop).
		SetFavicon(settings.Favicon).
		SetQRCodeSettings(settings.QRCodeSettings).
		SetQRCodeEnableLogo(settings.QRCodeEnableLogo).
		SetUseTipInsteadOfDonation(settings.UseTipInsteadOfDonation).
		SetShopLanding(settings.ShopLanding).
		SetDigitalItemsUrl(settings.DigitalItemsUrl).
		SetAbonementUrl(settings.AbonementUrl).
		SetAbonementEnabled(settings.AbonementEnabled).
		SetVoucherEnabled(settings.VoucherEnabled).
		SetPOSEnabled(settings.POSEnabled).
		SetWordPressInviteURL(settings.WordPressInviteURL).
		SetWordPressInviteAPIKey(settings.WordPressInviteAPIKey).
		SetWordPressInviteTTL(settings.WordPressInviteTTL).
		SetPrivacyPolicyUrl(settings.PrivacyPolicyUrl).
		SetMatomoUrl(settings.MatomoUrl).
		SetMatomoSiteId(settings.MatomoSiteId).
		SetOnlinePaperUrl(settings.OnlinePaperUrl).
		SetMailSenderName(settings.MailSenderName).
		SetDonationTrackingEnabled(settings.DonationTrackingEnabled).
		SetAGBRequired(settings.AGBRequired).
		SetDonationPageEnabled(settings.DonationPageEnabled).
		SetMatomoTrackCart(settings.MatomoTrackCart).
		SetFeedbackEnabled(settings.FeedbackEnabled).
		SetFeedbackEmail(settings.FeedbackEmail).
		SetNewsletterEnabled(settings.NewsletterEnabled).
		SetNewsletterFreeIssueEnabled(settings.NewsletterFreeIssueEnabled).
		SetNewsletterFormTitle(settings.NewsletterFormTitle).
		SetNewsletterFormIntro(settings.NewsletterFormIntro).
		SetNewsletterFreeIssueText(settings.NewsletterFreeIssueText).
		SetNewsletterConsentText(settings.NewsletterConsentText).
		SetNewsletterSuccessText(settings.NewsletterSuccessText).
		SetNewsletterCustomCSS(settings.NewsletterCustomCSS).
		SetNewsletterLogo(settings.NewsletterLogo).
		SetIDScanEnabled(settings.IDScanEnabled).
		SetNextcloudEnabled(settings.NextcloudEnabled).
		SetSteckbriefEnabled(settings.SteckbriefEnabled).
		SetNextcloudURL(settings.NextcloudURL).
		SetNextcloudPublicURL(settings.NextcloudPublicURL).
		SetNextcloudUsername(settings.NextcloudUsername).
		SetNextcloudAppPassword(settings.NextcloudAppPassword).
		SetNextcloudVendorRoot(settings.NextcloudVendorRoot).
		SetOdooWebhookURL(settings.OdooWebhookURL).
		SetOdooWebhookToken(settings.OdooWebhookToken).
		SetOdooDBFilter(settings.OdooDBFilter).
		SetAccountingReportEmail(settings.AccountingReportEmail).
		SetPaymentCountryCode(settings.PaymentCountryCode).
		SetPaymentLanguage(settings.PaymentLanguage)

	// Update main item if present
	if settings.Edges.MainItem != nil {
		update.SetMainItemID(settings.Edges.MainItem.ID)
	}

	err = update.Exec(context.Background())
	if err != nil {
		log.Error("UpdateSettings: ", err)
		return err
	}

	if err = tx.Commit(); err != nil {
		return err
	}

	// Keep config.Config.OnlinePaperUrl's mirror fresh immediately, rather than waiting for
	// the next GetSettings() call elsewhere - see the comment there for why it's mirrored.
	config.Config.OnlinePaperUrl = settings.OnlinePaperUrl
	config.Config.MailSenderName = settings.MailSenderName
	config.Config.OdooWebhookURL = settings.OdooWebhookURL
	config.Config.OdooWebhookToken = settings.OdooWebhookToken
	config.Config.OdooDBFilter = settings.OdooDBFilter
	return nil
}

// InitiateDBSettings creates default settings if they don't exist
func (db *Database) InitiateDBSettings() (err error) {
	exists, err := db.EntClient.DBSettings.Query().Where(entdbsettings.ID(1)).Exist(context.Background())
	if err != nil {
		log.Error("InitiateDBSettings: check failed ", err)
		return err
	}

	if !exists {
		_, err = db.EntClient.DBSettings.Create().SetID(1).SetIsInitialized(false).Save(context.Background())
		if err != nil {
			log.Error("InitiateDBSettings: ", err)
			return err
		}
	}
	return nil
}

// UpdateDBSettings updates the settings in the database
func (db *Database) UpdateDBSettings(dbsettings DBSettings) (err error) {
	err = db.EntClient.DBSettings.UpdateOneID(1).
		SetIsInitialized(dbsettings.IsInitialized).
		Exec(context.Background())
	if err != nil {
		log.Error("UpdateDBSettings: ", err)
	}
	return err
}

// GetDBSettings returns the settings from the database
func (db *Database) GetDBSettings() (s DBSettings, err error) {
	res, err := db.EntClient.DBSettings.Query().Where(entdbsettings.ID(1)).Only(context.Background())
	if err != nil {
		log.Error("GetDBSettings: ", err)
		return s, err
	}
	s.ID = res.ID
	s.IsInitialized = res.IsInitialized
	return s, nil
}

// GetAccountingReportSentMonth returns the month (YYYY-MM) of the last accounting report mail
func (db *Database) GetAccountingReportSentMonth() (string, error) {
	res, err := db.EntClient.DBSettings.Query().Where(entdbsettings.ID(1)).Only(context.Background())
	if err != nil {
		log.Error("GetAccountingReportSentMonth: ", err)
		return "", err
	}
	return res.AccountingReportSentMonth, nil
}

// SetAccountingReportSentMonth stores the month (YYYY-MM) of the last accounting report mail
func (db *Database) SetAccountingReportSentMonth(month string) error {
	err := db.EntClient.DBSettings.UpdateOneID(1).
		SetAccountingReportSentMonth(month).
		Exec(context.Background())
	if err != nil {
		log.Error("SetAccountingReportSentMonth: ", err)
	}
	return err
}

// GetAccountingReportLastTo returns the last day (YYYY-MM-DD) of the last report exported or sent in the backoffice
func (db *Database) GetAccountingReportLastTo() (string, error) {
	res, err := db.EntClient.DBSettings.Query().Where(entdbsettings.ID(1)).Only(context.Background())
	if err != nil {
		log.Error("GetAccountingReportLastTo: ", err)
		return "", err
	}
	return res.AccountingReportLastTo, nil
}

// SetAccountingReportLastTo stores the last day (YYYY-MM-DD) of the last report exported or sent in the backoffice
func (db *Database) SetAccountingReportLastTo(day string) error {
	err := db.EntClient.DBSettings.UpdateOneID(1).
		SetAccountingReportLastTo(day).
		Exec(context.Background())
	if err != nil {
		log.Error("SetAccountingReportLastTo: ", err)
	}
	return err
}
