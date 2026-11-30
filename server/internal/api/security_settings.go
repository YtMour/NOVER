package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// tenantSecuritySettings is the wire contract for the tenant security switch.
// require_mfa is the tenant policy; mfa_enabled is always about the acting
// operator, so the console can explain why the switch is locked.
type tenantSecuritySettings struct {
	RequireMFA bool `json:"require_mfa"`
	MFAEnabled bool `json:"mfa_enabled"`
}

// tenantSecurityUpdate is the PUT body. require_mfa is a pointer so a missing
// field is a validation error instead of a silent "turn forced MFA off".
type tenantSecurityUpdate struct {
	RequireMFA *bool `json:"require_mfa"`
}

// normalize reports the requested policy and whether the body carried one.
func (update tenantSecurityUpdate) normalize() (bool, bool) {
	if update.RequireMFA == nil {
		return false, false
	}
	return *update.RequireMFA, true
}

// tenantSecurityBlocksSelf reports whether turning the switch on would lock the
// acting operator out on the next sign-in. Turning it off is always allowed,
// otherwise a wrong flip could never be reverted by the same account.
func tenantSecurityBlocksSelf(requireMFA, selfEnrolled bool) bool {
	return requireMFA && !selfEnrolled
}

// mountTenantSecurityRoutes registers the tenant security endpoints inside the
// operator route group (session already required). app.go wire-up is owned by
// the Lead, so this lives next to the handlers instead of inline in app.go.
func (a *App) mountTenantSecurityRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionSettingsRead)).Get("/security", a.getTenantSecurity)
	r.With(a.requirePermission(permissionSettingsManage)).Put("/security", a.updateTenantSecurity)
}

func (a *App) getTenantSecurity(w http.ResponseWriter, r *http.Request) {
	settings, err := a.loadTenantSecurity(r)
	if err != nil {
		a.logError(r, "load tenant security settings failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// loadTenantSecurity reads the tenant policy and the acting operator's MFA
// state in one round trip. The tenant always comes from the session; the
// caller may only read its own tenant.
func (a *App) loadTenantSecurity(r *http.Request) (tenantSecuritySettings, error) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var settings tenantSecuritySettings
	err := a.db.QueryRow(r.Context(), `
		SELECT t.require_mfa, (u.mfa_enabled_at IS NOT NULL AND u.mfa_secret IS NOT NULL)
		FROM tenants t
		JOIN operator_users u ON u.id=$2
		WHERE t.id=$1`, identity.TenantID, identity.UserID).Scan(&settings.RequireMFA, &settings.MFAEnabled)
	return settings, err
}

func (a *App) updateTenantSecurity(w http.ResponseWriter, r *http.Request) {
	var input tenantSecurityUpdate
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Enter require_mfa as a boolean.")
		return
	}
	requireMFA, provided := input.normalize()
	if !provided {
		writeError(w, http.StatusBadRequest, "invalid_security_settings", "require_mfa must be provided as a boolean.")
		return
	}
	identity, _ := operatorIdentityFromContext(r.Context())

	var selfEnrolled bool
	err := a.db.QueryRow(r.Context(), `SELECT (mfa_enabled_at IS NOT NULL AND mfa_secret IS NOT NULL) FROM operator_users WHERE id=$1`, identity.UserID).Scan(&selfEnrolled)
	if err != nil {
		a.logError(r, "load operator mfa state failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	if tenantSecurityBlocksSelf(requireMFA, selfEnrolled) {
		writeError(w, http.StatusConflict, "mfa_required_self", "Enable two-factor authentication for your own account before turning on forced MFA for this space.")
		return
	}

	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin tenant security update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `UPDATE tenants SET require_mfa=$2, updated_at=NOW() WHERE id=$1`, identity.TenantID, requireMFA); err != nil {
		a.logError(r, "save tenant security settings failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	eventID, err := randomID()
	if err != nil {
		a.logError(r, "create tenant security audit id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	if _, err := tx.Exec(r.Context(), `
		INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json)
		VALUES ($1,$2,$3,'TENANT_SECURITY_UPDATED','tenant',$4,jsonb_build_object('require_mfa',$5::boolean))`,
		eventID, identity.TenantID, operatorActor(r), identity.TenantID, requireMFA); err != nil {
		a.logError(r, "record tenant security audit failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit tenant security update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Tenant security settings could not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, tenantSecuritySettings{RequireMFA: requireMFA, MFAEnabled: selfEnrolled})
}
