package domain

type PermissionMode string

const (
	PermissionManual     PermissionMode = "manual"
	PermissionAutoReview PermissionMode = "auto-review"
	PermissionUnattended PermissionMode = "unattended"
	PermissionFullAccess PermissionMode = "full-access"
)

type PermissionsView struct {
	ID                string         `json:"id"`
	Current           PermissionMode `json:"current"`
	FullAccessAllowed bool           `json:"full_access_allowed"`
	HasActiveTask     bool           `json:"has_active_task,omitempty"`
}
