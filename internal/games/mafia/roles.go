/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

// Team represents a player's win-condition faction.
type Team string

const (
	TeamCivilian Team = "civilian"
	TeamMafia    Team = "mafia"
	TeamNeutral  Team = "neutral"
)

// Role represents a Mafia game role.
type Role string

const (
	RoleTown       Role = "Town"
	RoleMafia      Role = "Mafia"
	RoleDon        Role = "Don"
	RoleDetective  Role = "Detective"
	RoleDoctor     Role = "Doctor"
	RoleEscort     Role = "Escort"
	RoleManiac     Role = "Maniac"
	RoleVagrant    Role = "Witness"
	RoleBodyguard  Role = "Bodyguard"
	RoleLawyer     Role = "Lawyer"
	RoleSergeant   Role = "Sergeant"
	RoleMayor      Role = "Mayor"
	RoleJournalist Role = "Journalist"
	RoleLucky      Role = "Lucky"
	RoleKamikaze   Role = "Kamikaze"
	RoleSuicide    Role = "Suicide"
)

// ActionType represents a night action identifier used in callbacks and resolution.
type ActionType string

const (
	ActionMafiaKill        ActionType = "mafia_kill"
	ActionDoctorHeal       ActionType = "doctor_heal"
	ActionDetectiveCheck   ActionType = "detective_check"
	ActionDetectiveShoot   ActionType = "detective_shoot"
	ActionEscortBlock      ActionType = "escort_block"
	ActionManiacKill       ActionType = "maniac_kill"
	ActionBodyguardProtect ActionType = "bodyguard_protect"
	ActionLawyerDefend     ActionType = "lawyer_defend"
	ActionJournalistCheck  ActionType = "journalist_compare"
	ActionKamikazeRevenge  ActionType = "kamikaze_revenge"
)

// RoleInfo holds display metadata for a role.
type RoleInfo struct {
	Role        Role
	Emoji       string
	Team        Team
	Description string
	Action      ActionType
	ActionVerb  string
}

var roleCatalog = map[Role]RoleInfo{
	RoleTown: {
		Role:        RoleTown,
		Emoji:       "👨‍🌾",
		Team:        TeamCivilian,
		Description: "Ordinary townsfolk. You sleep at night and vote during the day. Win by eliminating all Mafia and the Maniac.",
	},
	RoleMafia: {
		Role:        RoleMafia,
		Emoji:       "🔪",
		Team:        TeamMafia,
		Description: "Syndicate member. At night you choose a victim together with the Don. Win when Mafia outnumber or equal the Town.",
		Action:      ActionMafiaKill,
		ActionVerb:  "eliminate",
	},
	RoleDon: {
		Role:        RoleDon,
		Emoji:       "👑",
		Team:        TeamMafia,
		Description: "Mafia boss. You lead the Mafia kill vote and investigate a player each night to find the Detective.",
		Action:      ActionMafiaKill,
		ActionVerb:  "eliminate",
	},
	RoleDetective: {
		Role:        RoleDetective,
		Emoji:       "🕵️‍♂️",
		Team:        TeamCivilian,
		Description: "Town Sheriff. Each night you investigate one player to learn whether they belong to the Mafia.",
		Action:      ActionDetectiveCheck,
		ActionVerb:  "investigate",
	},
	RoleDoctor: {
		Role:        RoleDoctor,
		Emoji:       "🏥",
		Team:        TeamCivilian,
		Description: "Healer. Each night you save one player from death (including yourself).",
		Action:      ActionDoctorHeal,
		ActionVerb:  "heal",
	},
	RoleEscort: {
		Role:        RoleEscort,
		Emoji:       "💋",
		Team:        TeamCivilian,
		Description: "Blocker. Each night you block one player's night action. Warning: if you visit the Maniac, you die.",
		Action:      ActionEscortBlock,
		ActionVerb:  "block",
	},
	RoleManiac: {
		Role:        RoleManiac,
		Emoji:       "🎭",
		Team:        TeamNeutral,
		Description: "Lone serial killer. Each night you kill one player. You play for yourself and win only if you are the last survivor.",
		Action:      ActionManiacKill,
		ActionVerb:  "kill",
	},
	RoleVagrant: {
		Role:        RoleVagrant,
		Emoji:       "🧙‍♂️",
		Team:        TeamCivilian,
		Description: "Night Witness. You watch from the shadows and learn the names of everyone who visits you at night.",
	},
	RoleBodyguard: {
		Role:        RoleBodyguard,
		Emoji:       "🛡️",
		Team:        TeamCivilian,
		Description: "Protector. Each night you guard one player; if the Mafia attacks your ward, you sacrifice yourself to save them.",
		Action:      ActionBodyguardProtect,
		ActionVerb:  "protect",
	},
	RoleLawyer: {
		Role:        RoleLawyer,
		Emoji:       "⚖️",
		Team:        TeamCivilian,
		Description: "Advocate. Each night you defend one player, masking Mafia alignment from investigations and sacrificing yourself if the Town votes to execute your ward.",
		Action:      ActionLawyerDefend,
		ActionVerb:  "defend",
	},
	RoleSergeant: {
		Role:        RoleSergeant,
		Emoji:       "🎖️",
		Team:        TeamCivilian,
		Description: "Deputy. You receive the Detective's investigation results and automatically step up as acting Detective if the Detective dies or leaves.",
	},
	RoleMayor: {
		Role:        RoleMayor,
		Emoji:       "🏛️",
		Team:        TeamCivilian,
		Description: "City Leader. Your vote counts double (2x) during Day nominations and Judgement voting.",
	},
	RoleJournalist: {
		Role:        RoleJournalist,
		Emoji:       "📰",
		Team:        TeamCivilian,
		Description: "Reporter. Each night you compare two alive players to learn whether they belong to the same team or different teams.",
		Action:      ActionJournalistCheck,
		ActionVerb:  "compare",
	},
	RoleLucky: {
		Role:        RoleLucky,
		Emoji:       "🍀",
		Team:        TeamCivilian,
		Description: "Fortunate. Once per match, you have a 50% chance to survive a lethal night attack.",
	},
	RoleKamikaze: {
		Role:        RoleKamikaze,
		Emoji:       "💣",
		Team:        TeamCivilian,
		Description: "Explosive Avenger. If executed by Day Judgement vote, you may drag one alive player down with you.",
		Action:      ActionKamikazeRevenge,
		ActionVerb:  "drag down",
	},
	RoleSuicide: {
		Role:        RoleSuicide,
		Emoji:       "🤡",
		Team:        TeamNeutral,
		Description: "Chaos Jester. You have no night action and achieve an immediate solo victory if the Town executes you by Day Judgement.",
	},
}

// AllRoles returns all implemented Mafia roles in display order.
func AllRoles() []Role {
	return []Role{
		RoleTown,
		RoleMafia,
		RoleDon,
		RoleDetective,
		RoleSergeant,
		RoleDoctor,
		RoleEscort,
		RoleBodyguard,
		RoleLawyer,
		RoleMayor,
		RoleJournalist,
		RoleLucky,
		RoleKamikaze,
		RoleVagrant,
		RoleManiac,
		RoleSuicide,
	}
}

// GetRoleInfo returns metadata for a role.
func GetRoleInfo(r Role) RoleInfo {
	if info, ok := roleCatalog[r]; ok {
		return info
	}
	return roleCatalog[RoleTown]
}

// GetTeam returns the Team for the given role.
func GetTeam(r Role) Team {
	return GetRoleInfo(r).Team
}

// GetRolesPool returns the scaled role list for a given player count.
func GetRolesPool(count int) []Role {
	if count <= 0 {
		return nil
	}
	if count < 4 {
		pool := make([]Role, count)
		pool[0] = RoleMafia
		for i := 1; i < count; i++ {
			pool[i] = RoleTown
		}
		return pool
	}

	templates := map[int][]Role{
		4:  {RoleMafia, RoleDetective, RoleDoctor, RoleTown},
		5:  {RoleDon, RoleDetective, RoleDoctor, RoleSergeant, RoleTown},
		6:  {RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleSergeant},
		7:  {RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleLawyer, RoleTown},
		8:  {RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleManiac, RoleMayor, RoleBodyguard},
		9:  {RoleMafia, RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleManiac, RoleVagrant, RoleJournalist},
		10: {RoleMafia, RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleManiac, RoleVagrant, RoleLucky, RoleMayor},
		11: {RoleMafia, RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleManiac, RoleVagrant, RoleBodyguard, RoleSergeant, RoleLucky},
		12: {RoleMafia, RoleMafia, RoleMafia, RoleDon, RoleDetective, RoleDoctor, RoleEscort, RoleManiac, RoleBodyguard, RoleLawyer, RoleKamikaze, RoleSuicide},
	}

	if count >= 12 {
		pool := make([]Role, count)
		copy(pool, templates[12])
		extraSpecials := []Role{RoleSergeant, RoleMayor, RoleJournalist, RoleLucky, RoleVagrant}
		specIdx := 0
		for i := 12; i < count; i++ {
			offset := i - 12
			if offset%4 == 3 {
				pool[i] = RoleMafia
			} else if specIdx < len(extraSpecials) {
				pool[i] = extraSpecials[specIdx]
				specIdx++
			} else {
				pool[i] = RoleTown
			}
		}
		return pool
	}

	base := templates[count]
	pool := make([]Role, len(base))
	copy(pool, base)
	return pool
}

// RoleFromActionCode maps a callback role/action code to a Role.
func RoleFromActionCode(code string) (Role, bool) {
	switch code {
	case "mafia":
		return RoleMafia, true
	case "don":
		return RoleDon, true
	case "detective":
		return RoleDetective, true
	case "doctor":
		return RoleDoctor, true
	case "escort":
		return RoleEscort, true
	case "maniac":
		return RoleManiac, true
	case "bodyguard":
		return RoleBodyguard, true
	case "lawyer":
		return RoleLawyer, true
	case "journalist":
		return RoleJournalist, true
	case "kamikaze":
		return RoleKamikaze, true
	default:
		return "", false
	}
}

// ActionCodeForRole returns the short callback code for a role's night action.
func ActionCodeForRole(r Role) string {
	switch r {
	case RoleMafia:
		return "mafia"
	case RoleDon:
		return "don"
	case RoleDetective:
		return "detective"
	case RoleDoctor:
		return "doctor"
	case RoleEscort:
		return "escort"
	case RoleManiac:
		return "maniac"
	case RoleBodyguard:
		return "bodyguard"
	case RoleLawyer:
		return "lawyer"
	case RoleJournalist:
		return "journalist"
	case RoleKamikaze:
		return "kamikaze"
	default:
		return ""
	}
}
