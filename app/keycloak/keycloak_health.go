package keycloak

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Nerzal/gocloak/v13"
	"github.com/augustin-wien/augustina-backend/health"
)

// requiredAdminRoles are the realm-management roles the service account needs for the backend
var requiredAdminRoles = []string{"manage-users", "view-users", "query-users", "query-groups"}

// optionalAdminRoles are only needed for the checks on this page
var optionalAdminRoles = []string{"view-realm", "view-clients"}

// excessAdminRoles give the service account more than the backend needs
var excessAdminRoles = []string{
	"realm-admin", "manage-realm", "manage-clients", "manage-authorization",
	"manage-events", "manage-identity-providers", "create-client", "impersonation",
}

// adminAPIScope is the client scope that Keycloak 26.8.2 and later require in a token
// for the admin API; tokens without it are rejected with 401
const adminAPIScope = "kc-admin-api"

// vendorRole is the realm role the frontend requires for vendors; the vendor group grants it
const vendorRole = "vendor"

// frontendClientID is the client the frontend logs in with and action mails redirect through
const frontendClientID = "frontend"

// RedirectTarget is a URI Keycloak has to accept as redirect URI of the frontend client
type RedirectTarget struct {
	Name string
	URI  string
}

// Health checks the connection to Keycloak, the permissions of the service account
// and the roles, groups and client settings the backend relies on. It changes nothing
// in Keycloak. licenseGroups are the license groups of the items, which should exist
// below the newspaper group; licenseGroupsErr is the error of reading them. redirects
// must be valid redirect URIs of the frontend client; the first one is also checked
// as web origin and post logout redirect URI.
func (k *Keycloak) Health(licenseGroups []string, licenseGroupsErr error, redirects ...RedirectTarget) health.Section {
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
	users, usersErr := k.checkUsersReadable()
	report.Add(users)
	report.Add(checkAdminAPIScope(token.AccessToken, usersErr))
	report.Add(k.checkRealmRoles())
	report.Add(k.checkGroups())
	report.Add(k.checkLicenseGroups(licenseGroups, licenseGroupsErr))
	report.Add(k.checkSMTP())
	if len(redirects) > 0 {
		report.Add(k.checkFrontendClient(redirects))
	}
	return report
}

// tokenClaims decodes the payload of the JWT accessToken into claims
func tokenClaims(accessToken string, claims any) error {
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return errors.New("das Token ist kein JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return fmt.Errorf("das Token kann nicht gelesen werden: %w", err)
	}
	if err := json.Unmarshal(payload, claims); err != nil {
		return fmt.Errorf("das Token kann nicht gelesen werden: %w", err)
	}
	return nil
}

// tokenClientRoles returns the roles of client in the access token. ok is false
// when the token contains no client roles at all.
func tokenClientRoles(accessToken, client string) (roles []string, ok bool, err error) {
	var claims struct {
		ResourceAccess map[string]struct {
			Roles []string `json:"roles"`
		} `json:"resource_access"`
	}
	if err := tokenClaims(accessToken, &claims); err != nil {
		return nil, false, err
	}
	if claims.ResourceAccess == nil {
		return nil, false, nil
	}
	return claims.ResourceAccess[client].Roles, true, nil
}

// checkAdminAPIScope checks that the token carries the kc-admin-api scope. adminErr
// is the error of an admin API request with the token, to tell a Keycloak that
// rejects tokens without the scope from an older one that doesn't need it yet.
func checkAdminAPIScope(accessToken string, adminErr error) health.Check {
	c := health.Check{ID: "admin-api-scope", Title: "Client-Scope „" + adminAPIScope + "“", Status: health.OK}
	var claims struct {
		Scope string `json:"scope"`
	}
	if err := tokenClaims(accessToken, &claims); err != nil {
		c.Status = health.Warning
		c.Message = "Scope nicht lesbar: " + err.Error()
		return c
	}
	if slices.Contains(strings.Fields(claims.Scope), adminAPIScope) {
		c.Message = "Im Token enthalten."
		return c
	}
	var apiErr *gocloak.APIError
	if errors.As(adminErr, &apiErr) && apiErr.Code == http.StatusUnauthorized {
		c.Status = health.Error
		c.Message = "Fehlt, Keycloak lehnt die Admin-API ab. Dem Client als Default-Scope zuweisen."
		return c
	}
	c.Status = health.Warning
	c.Message = "Fehlt. Ab Keycloak 26.8.2 nötig, dem Client als Default-Scope zuweisen."
	return c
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

// checkUsersReadable also returns the error of reading the users
func (k *Keycloak) checkUsersReadable() (health.Check, error) {
	c := health.Check{ID: "users", Title: "Benutzer", Status: health.OK}
	one := 1
	if _, err := k.Client.GetUsers(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{Max: &one}); err != nil {
		c.Status = health.Error
		c.Message = describeAPIError(err, "view-users")
		return c, err
	}
	count, err := k.Client.GetUserCount(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetUsersParams{})
	if err != nil {
		c.Message = "Lesbar."
		return c, nil
	}
	c.Message = fmt.Sprintf("%d Benutzer.", count)
	return c, nil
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
	for _, name := range []string{"admin", "backoffice", vendorRole} {
		if !slices.Contains(names, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		c.Message = "„admin“, „backoffice“ und „vendor“ vorhanden."
		return c
	}
	// Either admin or backoffice opens the backoffice, the frontend needs vendor for vendors
	c.Status = health.Warning
	if slices.Contains(missing, vendorRole) || (slices.Contains(missing, "admin") && slices.Contains(missing, "backoffice")) {
		c.Status = health.Error
	}
	c.Message = "Fehlen:"
	c.Details = missing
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
	var vendorGroupID string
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
		if p == paths[0] {
			vendorGroupID = id
		}
	}
	if len(missing) > 0 {
		c.Status = health.Error
		c.Message = "Fehlen:"
		c.Details = missing
		return c
	}

	mappings, err := k.Client.GetRoleMappingByGroupID(k.Context, k.adminAccessToken(), k.Realm, vendorGroupID)
	if err != nil {
		c.Status = health.Error
		c.Message = "Rollen von „" + paths[0] + "“ nicht lesbar: " + describeAPIError(err, "view-users")
		return c
	}
	hasVendorRole := false
	if mappings.RealmMappings != nil {
		for _, r := range *mappings.RealmMappings {
			if gocloak.PString(r.Name) == vendorRole {
				hasVendorRole = true
			}
		}
	}
	if !hasVendorRole {
		c.Status = health.Error
		c.Message = "„" + paths[0] + "“ weist die Rolle „vendor“ nicht zu."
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

// redirectAllowed reports whether Keycloak accepts uri for the valid redirect URIs of a
// client: exact matches, a trailing * matches any rest, relative ones start at rootURL
func redirectAllowed(uri string, valid []string, rootURL string) bool {
	for _, v := range valid {
		if strings.HasPrefix(v, "/") {
			v = strings.TrimRight(rootURL, "/") + v
		}
		if prefix, ok := strings.CutSuffix(v, "*"); ok {
			if strings.HasPrefix(uri, prefix) {
				return true
			}
		} else if v == uri {
			return true
		}
	}
	return false
}

// origin returns scheme and host of uri
func origin(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	return u.Scheme + "://" + u.Host
}

func (k *Keycloak) checkFrontendClient(redirects []RedirectTarget) health.Check {
	c := health.Check{ID: "frontend-client", Title: fmt.Sprintf("Client „%s“", frontendClientID), Status: health.OK}
	clientID := frontendClientID
	clients, err := k.Client.GetClients(k.Context, k.adminAccessToken(), k.Realm, gocloak.GetClientsParams{ClientID: &clientID})
	if err != nil {
		c.Status = health.Warning
		c.Message = "Nicht prüfbar: " + describeAPIError(err, "view-clients")
		return c
	}
	if len(clients) == 0 {
		c.Status = health.Error
		c.Message = "Fehlt."
		return c
	}
	client := clients[0]
	var valid, origins []string
	if client.RedirectURIs != nil {
		valid = *client.RedirectURIs
	}
	if client.WebOrigins != nil {
		origins = *client.WebOrigins
	}
	rootURL := gocloak.PString(client.RootURL)

	for _, r := range redirects {
		if !redirectAllowed(r.URI, valid, rootURL) {
			c.Status = health.Error
			c.Details = append(c.Details, fmt.Sprintf("Redirect-URI fehlt: %s (%s)", r.URI, r.Name))
		}
	}

	frontendOrigin := origin(redirects[0].URI)
	if !slices.Contains(origins, "*") && !slices.Contains(origins, frontendOrigin) &&
		!(slices.Contains(origins, "+") && redirectAllowed(redirects[0].URI, valid, rootURL)) {
		c.Status = health.Error
		c.Details = append(c.Details, "Web-Origin fehlt: "+frontendOrigin)
	}

	if client.Attributes != nil {
		if logout, ok := (*client.Attributes)["post.logout.redirect.uris"]; ok && logout != "+" {
			allowed := strings.Split(logout, "##")
			if !redirectAllowed(redirects[0].URI, allowed, rootURL) {
				c.Status = health.Worst(c.Status, health.Warning)
				c.Details = append(c.Details, "Logout-Redirect-URI fehlt: "+redirects[0].URI)
			}
		}
	}

	switch {
	case c.Status != health.OK:
		c.Message = "Falsch eingestellt:"
	case slices.Contains(valid, "*"):
		c.Status = health.Warning
		c.Message = "Erlaubt jede Redirect-URI."
	default:
		c.Message = "Redirect-URIs stimmen."
	}
	return c
}
