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

// requiredAdminRoles are the realm-management roles the service account needs for the backend
var requiredAdminRoles = []string{"manage-users", "view-users", "query-users", "query-groups"}

// optionalAdminRoles are only needed for the checks on this page
var optionalAdminRoles = []string{"view-realm"}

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
			Message: "Client nicht initialisiert, KEYCLOAK_* prüfen."})
		return report
	}

	token, err := k.LoginClient()
	if err != nil {
		msg := "Anmeldung fehlgeschlagen: " + err.Error()
		if isUnreachable(err) {
			msg = "Nicht erreichbar: " + err.Error()
		}
		report.Add(health.Check{ID: "connection", Title: "Anmeldung", Status: health.Error, Message: msg})
		return report
	}
	report.Add(health.Check{ID: "connection", Title: "Anmeldung", Status: health.OK,
		Message: fmt.Sprintf("Service-Account „%s“ angemeldet.", k.ClientID)})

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
		c.Message = "Rollen nicht lesbar: " + err.Error()
		return c
	}
	if !ok {
		c.Status = health.Warning
		c.Message = "Token enthält keine Client-Rollen."
		return c
	}

	var missing, missingOptional, excess []string
	for _, r := range requiredAdminRoles {
		if !slices.Contains(roles, r) {
			missing = append(missing, r)
		}
	}
	for _, r := range optionalAdminRoles {
		if !slices.Contains(roles, r) {
			missingOptional = append(missingOptional, r)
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
		c.Message = "Fehlende Rollen (realm-management):"
		c.Details = append(missing, missingOptional...)
	case len(missingOptional) > 0:
		c.Status = health.Warning
		c.Message = "Für diese Seite fehlt:"
		c.Details = missingOptional
	case len(excess) > 0:
		c.Status = health.Warning
		c.Message = "Mehr Rechte als nötig:"
		c.Details = excess
	default:
		c.Message = "Alle nötigen Rollen vorhanden."
	}
	return c
}

// describeAPIError explains a failed admin API request
func describeAPIError(err error, role string) string {
	var apiErr *gocloak.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusForbidden:
			return fmt.Sprintf("Zugriff verweigert, Rolle „%s“ fehlt.", role)
		case http.StatusUnauthorized:
			return "Token abgelehnt (401)."
		case 0:
			return "Nicht erreichbar: " + err.Error()
		}
	}
	return err.Error()
}

func (k *Keycloak) checkUsersReadable() health.Check {
	c := health.Check{ID: "users", Title: "Benutzer", Status: health.OK}
	one := 1
	if _, err := k.Client.GetUsers(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{Max: &one}); err != nil {
		c.Status = health.Error
		c.Message = describeAPIError(err, "view-users")
		return c
	}
	count, err := k.Client.GetUserCount(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{})
	if err != nil {
		c.Message = "Lesbar."
		return c
	}
	c.Message = fmt.Sprintf("%d Benutzer.", count)
	return c
}

func (k *Keycloak) checkRealmRoles() health.Check {
	c := health.Check{ID: "realm-roles", Title: "Realm-Rollen", Status: health.OK}
	roles, err := k.Client.GetRealmRoles(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetRoleParams{})
	if err != nil {
		c.Status = health.Warning
		c.Message = "Nicht prüfbar: " + describeAPIError(err, "view-realm")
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
		c.Message = "„admin“ und „backoffice“ vorhanden."
	case 1:
		c.Status = health.Warning
		c.Message = "„" + missing[0] + "“ fehlt."
	default:
		c.Status = health.Error
		c.Message = "„admin“ und „backoffice“ fehlen."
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
		c.Message = "Fehlen:"
		c.Details = missing
		return c
	}
	c.Message = "Alle vorhanden."
	return c
}

func (k *Keycloak) checkLicenseGroups(licenseGroups []string, readErr error) health.Check {
	c := health.Check{ID: "license-groups", Title: "Lizenzgruppen", Status: health.OK}
	if readErr != nil {
		c.Status = health.Error
		c.Message = "Nicht aus der Datenbank lesbar: " + readErr.Error()
		return c
	}
	if len(licenseGroups) == 0 {
		c.Message = "Keine."
		return c
	}
	parent := "/" + k.CustomerGroup + "/" + k.NewspaperGroup + "/"
	var missing []string
	for _, lg := range licenseGroups {
		id, err := k.groupIDByPath(parent + lg)
		if err != nil {
			c.Status = health.Error
			c.Message = describeAPIError(err, "query-groups")
			return c
		}
		if id == "" {
			missing = append(missing, parent+lg)
		}
	}
	if len(missing) > 0 {
		c.Status = health.Warning
		c.Message = "Fehlen in Keycloak:"
		c.Details = missing
		return c
	}
	c.Message = "Alle vorhanden."
	return c
}

func (k *Keycloak) checkSMTP() health.Check {
	c := health.Check{ID: "smtp", Title: "Mailversand von Keycloak", Status: health.OK}
	realm, err := k.Client.GetRealm(k.Context, k.adminAccessToken(), k.Realm)
	if err != nil {
		c.Status = health.Warning
		c.Message = "Nicht prüfbar: " + describeAPIError(err, "view-realm")
		return c
	}
	var smtp map[string]string
	if realm.SMTPServer != nil {
		smtp = *realm.SMTPServer
	}
	if smtp["host"] == "" || smtp["from"] == "" {
		c.Status = health.Error
		c.Message = "Kein SMTP-Server mit Absender im Realm."
		return c
	}
	c.Message = fmt.Sprintf("%s, Absender %s", smtp["host"], smtp["from"])
	return c
}
