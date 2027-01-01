package auth

// Role is an organization role. Roles apply to every game in the org.
type Role string

const (
	Owner     Role = "owner"
	Admin     Role = "admin"
	Developer Role = "developer"
	Viewer    Role = "viewer"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool {
	switch r {
	case Owner, Admin, Developer, Viewer:
		return true
	}
	return false
}

// EnvKind is development or production.
type EnvKind string

const (
	Development EnvKind = "development"
	Production  EnvKind = "production"
	// NoEnv is for actions that aren't tied to an environment (org, members, games).
	NoEnv EnvKind = ""
)

// Action is something a console user can do. The matrix is TECH_SPEC §4.2,
// taken from console-billing.html.
type Action string

const (
	ActRead          Action = "read"           // dashboards, players, config, experiments
	ActExportPlayers Action = "export_players" // export player data
	ActEditData      Action = "edit_data"      // storage, players, leaderboards, lobbies, experiments (drafts)
	ActEditDraft     Action = "edit_draft"     // Remote Config drafts
	ActPublish       Action = "publish"        // publish config, start/ship experiments, change rollouts
	ActPlayerAdmin   Action = "player_admin"   // ban, reset, delete player, end session
	ActPublicKeys    Action = "public_keys"    // create/revoke public client keys
	ActServerKeys    Action = "server_keys"    // create/revoke server keys
	ActToggleModules Action = "toggle_modules" // built-in modules on/off
	ActManageGame    Action = "manage_game"    // create/rename/delete games, environment settings, retention
	ActManageMembers Action = "manage_members" // invite, change roles, remove
	ActManageOrg     Action = "manage_org"     // delete org, transfer ownership
)

// AllActions lists every action, for the permissions endpoint and tests.
var AllActions = []Action{
	ActRead, ActExportPlayers, ActEditData, ActEditDraft, ActPublish, ActPlayerAdmin,
	ActPublicKeys, ActServerKeys, ActToggleModules, ActManageGame, ActManageMembers, ActManageOrg,
}

// Can reports whether role may perform action in an environment of the
// given kind. Unknown roles or actions are denied.
func Can(role Role, action Action, env EnvKind) bool {
	switch role {
	case Owner:
		return isKnown(action)
	case Admin:
		return isKnown(action) && action != ActManageOrg
	case Developer:
		switch action {
		case ActRead, ActExportPlayers, ActEditDraft:
			return true
		case ActEditData, ActPublish, ActPlayerAdmin, ActPublicKeys, ActToggleModules:
			// Full Development access; Production is read-only except drafts.
			return env == Development
		}
		return false
	case Viewer:
		return action == ActRead
	}
	return false
}

func isKnown(a Action) bool {
	for _, k := range AllActions {
		if k == a {
			return true
		}
	}
	return false
}

// CanAssign reports whether actor may give target role to someone (or change
// someone who currently has role current). Only the Owner manages Admins'
// peers at the Owner level; ownership moves only by transfer.
func CanAssign(actor, current, target Role) bool {
	if !Can(actor, ActManageMembers, NoEnv) || target == Owner || current == Owner {
		return false
	}
	return target.Valid()
}
