package keycloak

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Nerzal/gocloak/v13"
	"github.com/augustin-wien/augustina-backend/health"
)

type adminRole struct {
	name    string
	purpose string
}

// requiredAdminRoles are the realm-management roles the service account needs for the backend
var requiredAdminRoles = []adminRole{
	{"manage-users", "Benutzer anlegen und ändern, Gruppen anlegen und zuweisen, Aktions-Mails senden"},
	{"view-users", "Benutzer, ihre Rollen und Gruppen lesen (Anmeldung im Backend)"},
	{"query-users", "Benutzer nach E-Mail suchen"},
	{"query-groups", "Gruppen suchen"},
}

// optionalAdminRoles are only needed for the checks on this page
var optionalAdminRoles = []adminRole{
	{"view-realm", "Realm-Rollen und E-Mail-Einstellungen des Realms für diese Prüfung lesen"},
}

// excessAdminRoles give the service account more than the backend needs
var excessAdminRoles = []string{
	"realm-admin", "manage-realm", "manage-clients", "manage-authorization",
	"manage-events", "manage-identity-providers", "create-client", "impersonation",
}

// Health checks the connection to Keycloak, the permissions of the service account
// and the roles and groups the backend relies on. It changes nothing in Keycloak.
// licenseGroups are the license groups of the items, which should exist below the
// newspaper group; licenseGroupsErr is the error of reading them.
func (k *Keycloak) Health(licenseGroups []string, licenseGroupsErr error) health.Section {
	report := health.NewSection("keycloak", "Keycloak",
		fmt.Sprintf("%s · Realm „%s“ · Client „%s“", k.hostname, k.Realm, k.ClientID))
	if k.Client == nil {
		report.Add(health.Check{ID: "connection", Title: "Verbindung", Status: health.Error,
			Message: "Der Keycloak-Client ist nicht initialisiert. KEYCLOAK_HOST, KEYCLOAK_REALM, KEYCLOAK_CLIENT_ID und KEYCLOAK_CLIENT_SECRET prüfen."})
		return report
	}

	token, err := k.LoginClient()
	if err != nil {
		msg := "Der Service-Account kann sich nicht anmelden: " + err.Error()
		if isUnreachable(err) {
			msg = "Keycloak ist nicht erreichbar: " + err.Error()
		}
		report.Add(health.Check{ID: "connection", Title: "Verbindung und Anmeldung", Status: health.Error, Message: msg})
		return report
	}
	report.Add(health.Check{ID: "connection", Title: "Verbindung und Anmeldung", Status: health.OK,
		Message: fmt.Sprintf("Der Service-Account „%s“ hat sich angemeldet, das Token ist %d Sekunden gültig.", k.ClientID, token.ExpiresIn)})

	report.Add(checkServiceAccountRoles(token.AccessToken))

	k.checkAdminToken()
	report.Add(k.checkUsersReadable())
	report.Add(k.checkRealmRoles())
	report.Add(k.checkGroups())
	report.Add(k.checkLicenseGroups(licenseGroups, licenseGroupsErr))
	report.Add(k.checkSMTP())
	return report
}

// tokenClientRoles returns the roles of client in the access token. ok is false
// when the token contains no client roles at all.
func tokenClientRoles(accessToken, client string) (roles []string, ok bool, err error) {
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return nil, false, errors.New("das Token ist kein JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false, fmt.Errorf("das Token kann nicht gelesen werden: %w", err)
	}
	var claims struct {
		ResourceAccess map[string]struct {
			Roles []string `json:"roles"`
		} `json:"resource_access"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, false, fmt.Errorf("das Token kann nicht gelesen werden: %w", err)
	}
	if claims.ResourceAccess == nil {
		return nil, false, nil
	}
	return claims.ResourceAccess[client].Roles, true, nil
}

func checkServiceAccountRoles(accessToken string) health.Check {
	c := health.Check{ID: "service-account-roles", Title: "Rechte des Service-Accounts", Status: health.OK}
	roles, ok, err := tokenClientRoles(accessToken, "realm-management")
	if err != nil {
		c.Status = health.Warning
		c.Message = "Die Rollen des Service-Accounts sind nicht lesbar (" + err.Error() + "). Die folgenden Prüfungen zeigen, was der Service-Account tatsächlich darf."
		return c
	}
	if !ok {
		c.Status = health.Warning
		c.Message = "Das Token enthält keine Client-Rollen (Client-Scope „roles“ fehlt). Die folgenden Prüfungen zeigen, was der Service-Account tatsächlich darf."
		return c
	}

	var missing, missingOptional, excess []string
	for _, r := range requiredAdminRoles {
		if !slices.Contains(roles, r.name) {
			missing = append(missing, r.name+": "+r.purpose)
		}
	}
	for _, r := range optionalAdminRoles {
		if !slices.Contains(roles, r.name) {
			missingOptional = append(missingOptional, r.name+": "+r.purpose)
		}
	}
	for _, r := range excessAdminRoles {
		if slices.Contains(roles, r) {
			excess = append(excess, r)
		}
	}

	switch {
	case len(missing) > 0:
		c.Status = health.Error
		c.Message = "Dem Service-Account fehlen Rollen des Clients „realm-management“:"
		c.Details = append(missing, missingOptional...)
	case len(missingOptional) > 0:
		c.Status = health.Warning
		c.Message = "Der Service-Account hat alle Rollen für den Betrieb, für diese Prüfung fehlt:"
		c.Details = missingOptional
	case len(excess) > 0:
		c.Status = health.Warning
		c.Message = "Der Service-Account hat alle nötigen Rollen, aber auch mehr Rechte als das Backend braucht. Diese Rollen können entfernt werden:"
		c.Details = excess
	default:
		c.Message = "Der Service-Account hat alle nötigen Rollen."
	}
	if c.Status == health.OK {
		c.Details = []string{"Rollen: " + strings.Join(roles, ", ")}
	}
	return c
}

// describeAPIError explains a failed admin API request
func describeAPIError(err error, role string) string {
	var apiErr *gocloak.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusForbidden:
			return fmt.Sprintf("Keycloak verweigert den Zugriff (403). Dem Service-Account fehlt die Rolle „%s“.", role)
		case http.StatusUnauthorized:
			return "Keycloak lehnt das Token des Service-Accounts ab (401)."
		case 0:
			return "Keycloak ist nicht erreichbar: " + err.Error()
		}
	}
	return err.Error()
}

func (k *Keycloak) checkUsersReadable() health.Check {
	c := health.Check{ID: "users", Title: "Benutzer lesen", Status: health.OK}
	one := 1
	if _, err := k.Client.GetUsers(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{Max: &one}); err != nil {
		c.Status = health.Error
		c.Message = describeAPIError(err, "view-users")
		return c
	}
	count, err := k.Client.GetUserCount(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{})
	if err != nil {
		c.Message = "Benutzer können gelesen werden."
		return c
	}
	c.Message = fmt.Sprintf("Benutzer können gelesen werden (%d Benutzer im Realm).", count)
	return c
}

func (k *Keycloak) checkRealmRoles() health.Check {
	c := health.Check{ID: "realm-roles", Title: "Realm-Rollen für das Backoffice", Status: health.OK}
	roles, err := k.Client.GetRealmRoles(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetRoleParams{})
	if err != nil {
		c.Status = health.Warning
		c.Message = "Die Realm-Rollen können nicht geprüft werden: " + describeAPIError(err, "view-realm")
		return c
	}
	names := make([]string, 0, len(roles))
	for _, r := range roles {
		if r.Name != nil {
			names = append(names, *r.Name)
		}
	}
	var missing []string
	for _, name := range []string{"admin", "backoffice"} {
		if !slices.Contains(names, name) {
			missing = append(missing, name)
		}
	}
	switch len(missing) {
	case 0:
		c.Message = "Die Rollen „admin“ und „backoffice“ für den Zugang zum Backoffice existieren."
	case 1:
		c.Status = health.Warning
		c.Message = "Die Rolle „" + missing[0] + "“ fehlt. Das Backoffice ist nur mit der anderen Rolle zugänglich."
	default:
		c.Status = health.Error
		c.Message = "Die Rollen „admin“ und „backoffice“ fehlen. Ohne eine davon kommt niemand ins Backoffice."
	}
	return c
}

func (k *Keycloak) checkGroups() health.Check {
	c := health.Check{ID: "groups", Title: "Gruppen", Status: health.OK}
	paths := []string{
		"/" + k.VendorGroup,
		"/" + k.CustomerGroup,
		"/" + k.BackofficeGroup,
		"/" + k.CustomerGroup + "/" + k.NewspaperGroup,
	}
	var missing []string
	for _, p := range paths {
		id, err := k.groupIDByPath(p)
		if err != nil {
			c.Status = health.Error
			c.Message = describeAPIError(err, "query-groups")
			return c
		}
		if id == "" {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		c.Status = health.Error
		c.Message = "Diese Gruppen fehlen. Das Backend legt sie beim Start an; fehlen sie trotzdem, darf der Service-Account keine Gruppen anlegen (manage-users):"
		c.Details = missing
		return c
	}
	c.Message = "Alle Gruppen existieren."
	c.Details = paths
	return c
}

func (k *Keycloak) checkLicenseGroups(licenseGroups []string, readErr error) health.Check {
	c := health.Check{ID: "license-groups", Title: "Lizenzgruppen der Ausgaben", Status: health.OK}
	if readErr != nil {
		c.Status = health.Error
		c.Message = "Die Lizenzgruppen der Ausgaben können nicht aus der Datenbank gelesen werden: " + readErr.Error()
		return c
	}
	if len(licenseGroups) == 0 {
		c.Message = "Keine Ausgabe hat eine Lizenzgruppe."
		return c
	}
	parent := "/" + k.CustomerGroup + "/" + k.NewspaperGroup + "/"
	var missing, present []string
	for _, lg := range licenseGroups {
		id, err := k.groupIDByPath(parent + lg)
		if err != nil {
			c.Status = health.Error
			c.Message = describeAPIError(err, "query-groups")
			return c
		}
		if id == "" {
			missing = append(missing, parent+lg)
		} else {
			present = append(present, parent+lg)
		}
	}
	if len(missing) > 0 {
		c.Status = health.Warning
		c.Message = "Diese Lizenzgruppen gibt es in Keycloak noch nicht. Sie werden beim ersten Kauf angelegt; ist der Name falsch geschrieben, erhalten Kund*innen keinen Zugang:"
		c.Details = missing
		return c
	}
	c.Message = "Alle Lizenzgruppen existieren."
	c.Details = present
	return c
}

func (k *Keycloak) checkSMTP() health.Check {
	c := health.Check{ID: "smtp", Title: "E-Mail-Versand von Keycloak", Status: health.OK}
	realm, err := k.Client.GetRealm(k.Context, k.adminAccessToken(), k.Realm)
	if err != nil {
		c.Status = health.Warning
		c.Message = "Die E-Mail-Einstellungen können nicht geprüft werden: " + describeAPIError(err, "view-realm")
		return c
	}
	var smtp map[string]string
	if realm.SMTPServer != nil {
		smtp = *realm.SMTPServer
	}
	if smtp["host"] == "" || smtp["from"] == "" {
		c.Status = health.Error
		c.Message = "Im Realm ist kein SMTP-Server mit Absender eingetragen. Mails zum Zurücksetzen des Passworts und zur Bestätigung der E-Mail-Adresse können nicht gesendet werden."
		return c
	}
	c.Message = fmt.Sprintf("Keycloak sendet Mails über %s als %s.", smtp["host"], smtp["from"])
	return c
}
