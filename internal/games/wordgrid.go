/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	GridSize             = 8
	TargetWordCount      = 10
	MinBonusWordCount    = 3
	MaxBonusWordCount    = 5
	MaxPlacementAttempts = 50
	DefaultRoundTimeout  = 15 * time.Minute
	BoardEditInterval    = 1900 * time.Millisecond
)

var ErrGameAlreadyActive = errors.New("word grid round already active")

// GuessResult classifies a player's word guess against the placement registry.
type GuessResult int

const (
	GuessInvalid GuessResult = iota
	GuessAlreadyFound
	GuessTargetHit
	GuessBonusHit
)

// GuessOutcome describes the result and points awarded for a single guess.
type GuessOutcome struct {
	Result       GuessResult
	Word         string
	Points       int
	TargetsFound int
	TotalTargets int
	BonusFound   int
	TotalBonus   int
	Completed    bool
}

// PlacedWord records an exact placed word in the 8x8 grid registry.
type PlacedWord struct {
	Word       string
	Row        int
	Col        int
	StartRow   int
	StartCol   int
	EndRow     int
	EndCol     int
	DirRow     int
	DirCol     int
	IsBonus    bool
	Found      bool
	FoundOrder int
	FoundBy    string
	FoundByID  int64
	Points     int
}

// PlayerScore tracks a player's points and words found in a single round.
type PlayerScore struct {
	UserID     int64
	Name       string
	Points     int
	WordsFound int
}

// WordGridGame holds the per-chat state for an active Word Grid round.
type WordGridGame struct {
	mu                sync.Mutex
	ChatID            int64
	BoardMessageID    int64
	Grid              [GridSize][GridSize]rune
	TargetWords       map[string]*PlacedWord
	TargetOrder       []string
	BonusWords        map[string]*PlacedWord
	BonusOrder        []string
	TargetsFoundCount int
	BonusFoundCount   int
	Scores            map[int64]*PlayerScore
	Ended             bool

	boardEditTimer   *time.Timer
	lastBoardEdit    time.Time
	lastMediaRefresh time.Time
	dirtyBoard       bool
	inactivityTimer  *time.Timer
	onTimeout        func(chatID int64, summary *RoundSummary)
}

// RoundSummary is an immutable snapshot used for final scorecards and board rendering.
type RoundSummary struct {
	ChatID         int64
	BoardMessageID int64
	Grid           [GridSize][GridSize]rune
	GridText       string
	TargetsFound   int
	TotalTargets   int
	BonusFound     int
	TotalBonus     int
	TargetWords    []*PlacedWord
	FoundTargets   []*PlacedWord
	UnfoundTargets []string
	FoundBonus     []*PlacedWord
	UnfoundBonus   []string
	Leaderboard    []PlayerScore
	TimedOut       bool
}

var directions8 = [8][2]int{
	{0, 1},   // right
	{0, -1},  // left
	{1, 0},   // down
	{-1, 0},  // up
	{1, 1},   // down-right
	{1, -1},  // down-left
	{-1, 1},  // up-right
	{-1, -1}, // up-left
}

// curatedDictionary holds clean, profanity-filtered 3..8 letter uppercase English words.
var curatedDictionary = []string{
	// 3-letter words
	"ACE", "ACT", "AIR", "ANT", "ARC", "ARM", "ART", "ASH", "AXE", "BAD",
	"BAG", "BAR", "BAT", "BAY", "BEE", "BOX", "BOY", "BUG", "BUS", "CAB",
	"CAP", "CAR", "CAT", "COB", "COD", "CUP", "DAY", "DEN", "DEW", "DOG",
	"DOT", "DRY", "EAR", "EEL", "EGG", "ELF", "ELM", "ERA", "EVE", "EYE",
	"FAN", "FIG", "FIN", "FIR", "FLY", "FOG", "FOX", "FUN", "GEM", "HAT",
	"HEN", "HIP", "HOP", "ICE", "INK", "IVY", "JAM", "JAR", "JET", "JOY",
	"KEY", "KID", "KIT", "LAB", "LAP", "LAW", "LEG", "LID", "LIP", "LOG",
	"MAP", "MAT", "MIX", "MOB", "MOP", "MUD", "MUG", "NAP", "NET", "NEW",
	"NOD", "NUT", "OAK", "OAR", "OAT", "ODD", "OIL", "OLD", "ORB", "ORE",
	"OWL", "PAD", "PAN", "PAW", "PEA", "PEN", "PET", "PIE", "PIG", "PIN",
	"PIT", "POD", "POP", "POT", "PRO", "PUB", "PUP", "RAG", "RAM", "RAT",
	"RAY", "RED", "RIB", "RIM", "ROB", "ROD", "ROW", "RUG", "RUN", "RYE",
	"SEA", "SET", "SIP", "SIT", "SKY", "SON", "SOY", "SPA", "SPY", "SUN",
	"TAB", "TAG", "TAN", "TAP", "TAR", "TEA", "TEN", "TIE", "TIN", "TIP",
	"TOE", "TON", "TOP", "TOY", "TUB", "TUG", "URN", "VAN", "VAT", "VET",
	"VOW", "WAX", "WAY", "WEB", "WET", "WIG", "WIN", "WIT", "WOE", "WOK",
	"YAM", "YAW", "YES", "ZAP", "ZEN", "ZIP", "ZOO",

	// 4-letter words
	"ARCH", "AREA", "ARMY", "ATOM", "AURA", "AUTO", "AXIS", "BABY", "BACK", "BALL",
	"BAND", "BANK", "BARK", "BARN", "BASE", "BASS", "BATH", "BEAD", "BEAK", "BEAM",
	"BEAN", "BEAR", "BEAT", "BELL", "BELT", "BEND", "BIKE", "BIRD", "BITE", "BLUE",
	"BOAT", "BODY", "BOLD", "BOLT", "BOND", "BONE", "BOOK", "BOOM", "BOOT", "BORN",
	"BOSS", "BOWL", "BULB", "BULL", "BURN", "BUSH", "BUSY", "CAFE", "CAGE", "CAKE",
	"CALM", "CAMP", "CANE", "CAPE", "CARD", "CARE", "CART", "CASE", "CASH", "CAST",
	"CAVE", "CHEF", "CHIN", "CHIP", "CITY", "CLAM", "CLAN", "CLAP", "CLAW", "CLAY",
	"CLIP", "CLUB", "CLUE", "COAL", "COAT", "CODE", "COIL", "COIN", "COLD", "COLT",
	"COMB", "CONE", "COOK", "COOL", "COPE", "COPY", "CORD", "CORE", "CORK", "CORN",
	"COST", "COZY", "CRAB", "CREW", "CROP", "CROW", "CUBE", "CULT", "CURB", "CURE",
	"CURL", "CUTE", "CYAN", "DAMP", "DARE", "DARK", "DART", "DASH", "DATA", "DATE",
	"DAWN", "DAYS", "DEAL", "DEAR", "DECK", "DEED", "DEEP", "DEER", "DEMO", "DESK",
	"DIAL", "DICE", "DIET", "DIME", "DINE", "DIRT", "DISC", "DISH", "DISK", "DIVE",
	"DOCK", "DOES", "DOLL", "DOME", "DONE", "DOOR", "DOSE", "DOVE", "DOWN", "DRAW",
	"DREW", "DRIP", "DROP", "DRUM", "DUCK", "DUEL", "DUET", "DUKE", "DULL", "DUNE",
	"DUSK", "DUST", "DUTY", "EACH", "EARL", "EARN", "EASE", "EAST", "EASY", "ECHO",
	"EDGE", "EDIT", "ELSE", "EMIT", "EPIC", "EVEN", "EVER", "EXIT", "FACE", "FACT",
	"FADE", "FAIL", "FAIR", "FAKE", "FALL", "FAME", "FARE", "FARM", "FAST", "FATE",
	"FEAR", "FEAT", "FEED", "FEEL", "FEET", "FELL", "FELT", "FERN", "FEST", "FEUD",
	"FILE", "FILL", "FILM", "FIND", "FINE", "FIRE", "FIRM", "FISH", "FIST", "FIVE",
	"FLAG", "FLAME", "FLAT", "FLAW", "FLEE", "FLEW", "FLEX", "FLIP", "FLOW", "FOAM",
	"FOIL", "FOLD", "FOLK", "FOND", "FONT", "FOOD", "FOOL", "FOOT", "FORD", "FORE",
	"FORK", "FORM", "FORT", "FOUR", "FOWL", "FREE", "FROG", "FROM", "FUEL", "FULL",
	"FUME", "FUND", "FUSE", "FUZZ", "GAIN", "GALA", "GALE", "GAME", "GANG", "GARB",
	"GATE", "GAVE", "GAZE", "GEAR", "GENE", "GIFT", "GIRL", "GIVE", "GLAD", "GLEE",
	"GLEN", "GLOW", "GLUE", "GOAL", "GOAT", "GOLD", "GOLF", "GONE", "GOOD", "GOWN",
	"GRAB", "GRAD", "GRAM", "GRAY", "GREW", "GRID", "GRIM", "GRIN", "GRIP", "GRIT",
	"GROW", "GULF", "GULL", "GURU", "GUST", "HACK", "HAIL", "HAIR", "HALF", "HALL",
	"HALO", "HALT", "HAND", "HANG", "HARD", "HARE", "HARM", "HARP", "HART", "HASH",
	"HAST", "HATE", "HAUL", "HAVE", "HAWK", "HAZE", "HEAD", "HEAL", "HEAP", "HEAR",
	"HEAT", "HEED", "HEEL", "HEIR", "HELD", "HELM", "HELP", "HERB", "HERD", "HERE",
	"HERO", "HIDE", "HIGH", "HIKE", "HILL", "HINT", "HIRE", "HIVE", "HOLD", "HOLE",
	"HOLY", "HOME", "HOOD", "HOOK", "HOOP", "HOPE", "HORN", "HOSE", "HOST", "HOUR",
	"HUGE", "HULL", "HUMID", "HUNT", "HURT", "HUSH", "HYMN", "ICON", "IDEA", "IDLE",
	"IDOL", "INCH", "INFO", "INTO", "IRON", "ISLE", "ITEM", "JADE", "JAZZ", "JEAN",
	"JEEP", "JEST", "JOIN", "JOKE", "JOLT", "JUMP", "JUNE", "JUNK", "JURY", "JUST",
	"KEEN", "KEEP", "KELP", "KEPT", "KICK", "KILN", "KIND", "KING", "KISS", "KITE",
	"KNEE", "KNEW", "KNIT", "KNOB", "KNOT", "KNOW", "LACE", "LACK", "LADY", "LAID",
	"LAKE", "LAMB", "LAMP", "LAND", "LANE", "LARK", "LAST", "LATE", "LAUD", "LAVA",
	"LAWN", "LEAD", "LEAF", "LEAK", "LEAN", "LEAP", "LEFT", "LEND", "LENS", "LENT",
	"LESS", "LIAR", "LICK", "LIFE", "LIFT", "LIKE", "LILY", "LIMB", "LIME", "LIMP",
	"LINE", "LINK", "LINT", "LION", "LIST", "LIVE", "LOAD", "LOAF", "LOAN", "LOCK",
	"LOFT", "LOGO", "LONE", "LONG", "LOOK", "LOOP", "LORD", "LORE", "LOSE", "LOSS",
	"LOST", "LOUD", "LOVE", "LUCK", "LULL", "LUMP", "LUNG", "LURE", "LURK", "LUSH",
	"LUTE", "LYNX", "MACE", "MADE", "MAID", "MAIL", "MAIN", "MAKE", "MALE", "MALL",
	"MALT", "MANE", "MANY", "MARK", "MARS", "MASK", "MASS", "MAST", "MATE", "MATH",
	"MAZE", "MEAD", "MEAL", "MEAN", "MEAT", "MEEK", "MEET", "MELT", "MEMO", "MEND",
	"MENU", "MERE", "MESH", "MESS", "MILD", "MILE", "MILK", "MILL", "MIND", "MINE",
	"MINT", "MIRE", "MISS", "MIST", "MITE", "MITT", "MOAN", "MOAT", "MOCK", "MODE",
	"MOLD", "MOLE", "MOLT", "MONK", "MOOD", "MOON", "MOOR", "MORE", "MORN", "MOSS",
	"MOST", "MOTH", "MOVE", "MUCH", "MULE", "MUSE", "MUSH", "MUST", "MUTE", "MYTH",
	"NAIL", "NAME", "NAPE", "NAVY", "NEAR", "NEAT", "NECK", "NEED", "NEST", "NEWS",
	"NEXT", "NICE", "NICK", "NINE", "NODE", "NONE", "NOOK", "NOON", "NORM", "NOSE",
	"NOTE", "NOUN", "NOVA", "NUDE", "NULL", "NUMB", "OATH", "OBEY", "ODDS", "ODOR",
	"OKAY", "OMEN", "OMIT", "ONCE", "ONLY", "ONTO", "OOZE", "OPAL", "OPEN", "OPUS",
	"ORAL", "ORCA", "OVEN", "OVER", "PACE", "PACK", "PACT", "PAGE", "PAID", "PAIL",
	"PAIN", "PAIR", "PALE", "PALM", "PANE", "PANG", "PANT", "PARK", "PART", "PASS",
	"PAST", "PATH", "PAVE", "PAWN", "PEAK", "PEAL", "PEAR", "PEAT", "PECK", "PEEK",
	"PEEL", "PEER", "PELT", "PEND", "PERK", "PERM", "PEST", "PICK", "PIER", "PIKE",
	"PILE", "PILL", "PINE", "PINK", "PINT", "PIPE", "PLAN", "PLAY", "PLEA", "PLOD",
	"PLOT", "PLOW", "PLOY", "PLUG", "PLUM", "PLUS", "POEM", "POET", "POKE", "POLE",
	"POLL", "POLO", "POMP", "POND", "PONY", "POOL", "POOR", "POPE", "PORE", "PORK",
	"PORT", "POSE", "POST", "POUR", "PRAY", "PREP", "PREY", "PROD", "PROM", "PROP",
	"PROW", "PUFF", "PULL", "PULP", "PUMP", "PUNK", "PURE", "PURR", "PUSH", "PUTT",
	"QUAD", "QUAY", "QUIT", "QUIZ", "RACE", "RACK", "RAFT", "RAGE", "RAID", "RAIL",
	"RAIN", "RAKE", "RAMP", "RANG", "RANK", "RANT", "RARE", "RASH", "RATE", "RAVE",
	"READ", "REAL", "REAM", "REAP", "REAR", "REED", "REEF", "REEL", "REIN", "RELY",
	"REND", "RENT", "REST", "RICE", "RICH", "RIDE", "RIFT", "RING", "RIOT", "RIPE",
	"RISE", "RISK", "ROAD", "ROAM", "ROAR", "ROBE", "ROCK", "RODE", "ROLE", "ROLL",
	"ROOF", "ROOK", "ROOM", "ROOT", "ROPE", "ROSE", "ROSY", "ROUT", "ROVE", "RUBY",
	"RUDE", "RUIN", "RULE", "RUNG", "RUNT", "RUSE", "RUSH", "RUST", "SACK", "SAFE",
	"SAGE", "SAID", "SAIL", "SAKE", "SALE", "SALT", "SAME", "SAND", "SANE", "SANG",
	"SANK", "SASH", "SAVE", "SEAL", "SEAM", "SEAR", "SEAT", "SECT", "SEED", "SEEK",
	"SEEM", "SEEN", "SELF", "SELL", "SEND", "SENT", "SHED", "SHIN", "SHIP", "SHOD",
	"SHOE", "SHOP", "SHOT", "SHOW", "SHUN", "SHUT", "SICK", "SIDE", "SIFT", "SIGH",
	"SIGN", "SILK", "SILL", "SILO", "SING", "SINK", "SIRE", "SITE", "SIZE", "SKID",
	"SKIM", "SKIN", "SKIP", "SKIT", "SLAB", "SLAM", "SLAP", "SLAT", "SLED", "SLEW",
	"SLID", "SLIM", "SLIP", "SLIT", "SLOT", "SLOW", "SLUG", "SLUM", "SLUR", "SMOG",
	"SNAP", "SNIP", "SNOB", "SNOW", "SNUB", "SNUG", "SOAK", "SOAP", "SOAR", "SOCK",
	"SODA", "SOFA", "SOFT", "SOIL", "SOLD", "SOLE", "SOLO", "SOME", "SONG", "SOON",
	"SOOT", "SORE", "SORT", "SOUL", "SOUP", "SOUR", "SPAN", "SPAR", "SPAT", "SPEC",
	"SPED", "SPIN", "SPIT", "SPOT", "SPRY", "SPUD", "SPUN", "SPUR", "STAB", "STAG",
	"STAR", "STAY", "STEM", "STEP", "STEW", "STIR", "STOP", "STOW", "STUB", "STUD",
	"STUN", "SUCH", "SUIT", "SULK", "SUMP", "SUNG", "SUNK", "SURE", "SURF", "SWAN",
	"SWAP", "SWAT", "SWAY", "SWIM", "SYNC", "TACK", "TACT", "TAIL", "TAKE", "TALE",
	"TALK", "TALL", "TAME", "TANK", "TAPE", "TAPS", "TART", "TASK", "TAXI", "TEAK",
	"TEAL", "TEAM", "TEAR", "TELL", "TEND", "TENT", "TERM", "TEST", "TEXT", "THAN",
	"THAT", "THAW", "THEM", "THEN", "THEY", "THIN", "THIS", "THUD", "THUS", "TICK",
	"TIDE", "TIDY", "TIER", "TILE", "TILL", "TILT", "TIME", "TINT", "TINY", "TIRE",
	"TOAD", "TOIL", "TOLD", "TOLL", "TOMB", "TONE", "TOOK", "TOOL", "TOOT", "TORE",
	"TORN", "TORT", "TOSS", "TOUR", "TOWN", "TOYS", "TRAM", "TRAP", "TRAY", "TREE",
	"TREK", "TRIM", "TRIO", "TRIP", "TROD", "TROT", "TRUE", "TUBA", "TUBE", "TUCK",
	"TUFT", "TUNE", "TURF", "TURN", "TUSK", "TWIG", "TWIN", "TYPE", "UNIT", "UPON",
	"URGE", "USED", "USER", "VAIN", "VALE", "VANE", "VARY", "VASE", "VAST", "VEIL",
	"VEIN", "VENT", "VERB", "VERY", "VEST", "VETO", "VIAL", "VICE", "VIEW", "VINE",
	"VISA", "VOID", "VOLT", "VOTE", "WADE", "WAGE", "WAIL", "WAIT", "WAKE", "WALK",
	"WALL", "WAND", "WANE", "WANT", "WARD", "WARM", "WARN", "WARP", "WART", "WARY",
	"WASH", "WASP", "WAVE", "WAVY", "WAXY", "WEAK", "WEAL", "WEAN", "WEAR", "WEED",
	"WEEK", "WEEP", "WELD", "WELL", "WELT", "WENT", "WERE", "WEST", "WHAT", "WHEN",
	"WHIM", "WHIP", "WHIR", "WHOM", "WICK", "WIDE", "WIFE", "WILD", "WILL", "WILT",
	"WILY", "WIND", "WINE", "WING", "WINK", "WIPE", "WIRE", "WISE", "WISH", "WISP",
	"WITH", "WITS", "WOKE", "WOLF", "WOMB", "WOOD", "WOOL", "WORD", "WORE", "WORK",
	"WORM", "WORN", "WOVE", "WRAP", "WREN", "WRIT", "YANK", "YARD", "YARN", "YAWN",
	"YEAR", "YELL", "YOGA", "YOKE", "YOUR", "YULE", "ZEAL", "ZERO", "ZEST", "ZINC",
	"ZONE", "ZOOM",

	// 5-8 letter words
	"ALBUM", "AMBER", "ANGEL", "APPLE", "AUDIO", "AZURE", "BADGE", "BEACH", "BERRY", "BLAZE",
	"BLOOM", "BRAIN", "BRAVE", "BREAD", "BRICK", "BRUSH", "CABIN", "CAMEL", "CANDY", "CEDAR",
	"CHAIN", "CHAIR", "CHALK", "CHARM", "CHASE", "CHESS", "CHILL", "CHOIR", "CHORD", "CIVIC",
	"CLAIM", "CLEAR", "CLICK", "CLIFF", "CLOCK", "CLOUD", "CLOWN", "COACH", "COAST", "COLOR",
	"COMET", "CORAL", "COUNT", "CRAFT", "CRANE", "CREAM", "CREEK", "CRISP", "CROWN", "CRUSH",
	"DANCE", "DELTA", "DIARY", "DISCO", "DREAM", "DRIFT", "DRINK", "DRIVE", "EAGLE", "EARTH",
	"EMBER", "EQUAL", "FAITH", "FEAST", "FIBER", "FIELD", "FLAME", "FLASH", "FLEET", "FLOAT",
	"FLOCK", "FLOOR", "FLORA", "FLOUR", "FLUID", "FLUTE", "FOCUS", "FORCE", "FORGE", "FRAME",
	"FRESH", "FROST", "FRUIT", "FUNGI", "GHOST", "GIANT", "GLASS", "GLEAM", "GLIDE", "GLOBE",
	"GLORY", "GLOVE", "GRACE", "GRADE", "GRAIN", "GRAND", "GRAPE", "GRAPH", "GRASP", "GRASS",
	"GRAVE", "GREAT", "GREEN", "GREET", "GRILL", "GRIND", "GROVE", "GUARD", "GUESS", "GUEST",
	"GUIDE", "GUILD", "HABIT", "HAPPY", "HAVEN", "HEART", "HEAVY", "HEDGE", "HONEY", "HONOR",
	"HORSE", "HOTEL", "HOUSE", "HUMAN", "HUMOR", "IDEAL", "IMAGE", "INDEX", "INNER", "INPUT",
	"IVORY", "JELLY", "JEWEL", "JOKER", "JUDGE", "JUICE", "KARMA", "KAYAK", "KNIFE", "KNOCK",
	"LABEL", "LANCE", "LASER", "LATCH", "LAUGH", "LAYER", "LEARN", "LEASE", "LEMON", "LEVEL",
	"LIGHT", "LILAC", "LIMIT", "LINEN", "LIVER", "LOGIC", "LOTUS", "LUCKY", "LUNAR", "LUNCH",
	"LYRIC", "MAGIC", "MAJOR", "MAKER", "MANGO", "MAPLE", "MARCH", "MATCH", "MAYOR", "MEDAL",
	"MEDIA", "MELON", "MERCY", "METAL", "METER", "METRO", "MICRO", "MIGHT", "MINOR", "MIRTH",
	"MODEL", "MONEY", "MONTH", "MORAL", "MOTOR", "MOUNT", "MOUSE", "MOUTH", "MOVIE", "MUSIC",
	"NAVAL", "NERVE", "NEVER", "NIGHT", "NOBLE", "NOISE", "NORTH", "NOTCH", "NOVEL", "NURSE",
	"OASIS", "OCEAN", "OFFER", "OFTEN", "OLIVE", "ONION", "OPERA", "ORBIT", "ORDER", "ORGAN",
	"OTHER", "OTTER", "OUTER", "OWNER", "OXIDE", "OZONE", "PAINT", "PANEL", "PANIC", "PAPER",
	"PARTY", "PASTA", "PATCH", "PAUSE", "PEACE", "PEACH", "PEARL", "PECAN", "PEDAL", "PENNY",
	"PERCH", "PHASE", "PHONE", "PHOTO", "PIANO", "PIECE", "PILOT", "PINCH", "PIXEL", "PIZZA",
	"PLACE", "PLAIN", "PLANE", "PLANT", "PLATE", "PLAZA", "PLEAD", "PLUCK", "PLUMB", "PLUME",
	"POINT", "POISE", "POLAR", "PORCH", "POUND", "POWER", "PRANK", "PRESS", "PRICE", "PRIDE",
	"PRIME", "PRINT", "PRISM", "PRIZE", "PROBE", "PROOF", "PROUD", "PROVE", "PROXY", "PULSE",
	"PUNCH", "PUPIL", "PURSE", "QUAIL", "QUAKE", "QUEEN", "QUERY", "QUEST", "QUICK", "QUIET",
	"QUILT", "QUIRK", "QUOTA", "QUOTE", "RADAR", "RADIO", "RAISE", "RALLY", "RANCH", "RANGE",
	"RAPID", "RATIO", "REACH", "REACT", "READY", "REALM", "REBEL", "REFER", "REIGN", "RELAX",
	"RELAY", "RELIC", "REPLY", "RESET", "RIDER", "RIDGE", "RIFLE", "RIGHT", "RIGID", "RIVER",
	"ROAST", "ROBIN", "ROBOT", "ROCKY", "RODEO", "ROGER", "ROMAN", "ROOST", "ROUND", "ROUTE",
	"ROVER", "ROYAL", "RUGBY", "RULER", "RURAL", "SAINT", "SALAD", "SALON", "SALSA", "SANDY",
	"SAUCE", "SCALE", "SCARE", "SCARF", "SCENE", "SCENT", "SCOPE", "SCORE", "SCOUT", "SCRAP",
	"SENSE", "SERVE", "SEVEN", "SHADE", "SHAFT", "SHAKE", "SHALL", "SHAPE", "SHARE", "SHARK",
	"SHARP", "SHEEP", "SHEER", "SHEET", "SHELF", "SHELL", "SHIFT", "SHINE", "SHIRT", "SHOCK",
	"SHOOT", "SHORE", "SHORT", "SHOUT", "SHOVE", "SHOWN", "SHRUB", "SIGHT", "SIGMA", "SILKY",
	"SILLY", "SINCE", "SIREN", "SIXTH", "SIXTY", "SIZED", "SKATE", "SKILL", "SKIRT", "SKULL",
	"SLATE", "SLEEP", "SLEET", "SLICE", "SLIDE", "SLOPE", "SMALL", "SMART", "SMASH", "SMELL",
	"SMILE", "SMOKE", "SNACK", "SNAKE", "SNARE", "SNEAK", "SOLAR", "SOLID", "SOLVE", "SONIC",
	"SOUND", "SOUTH", "SPACE", "SPADE", "SPARE", "SPARK", "SPEAK", "SPEAR", "SPEED", "SPELL",
	"SPEND", "SPICE", "SPICY", "SPIKE", "SPILL", "SPINE", "SPIRE", "SPITE", "SPLIT", "SPOKE",
	"SPOON", "SPORT", "SPRAY", "SQUAD", "STACK", "STAFF", "STAGE", "STAIN", "STAIR", "STAKE",
	"STALE", "STALK", "STALL", "STAMP", "STAND", "STARE", "STARK", "START", "STATE", "STEAM",
	"STEEL", "STEEP", "STEER", "STICK", "STIFF", "STILL", "STING", "STOCK", "STONE", "STOOL",
	"STORE", "STORM", "STORY", "STOVE", "STRAP", "STRAW", "STRAY", "STRIP", "STUDY", "STUFF",
	"STYLE", "SUGAR", "SUITE", "SUNNY", "SUPER", "SURGE", "SWAMP", "SWARM", "SWEAT", "SWEEP",
	"SWEET", "SWIFT", "SWING", "SWIRL", "SWORD", "SYRUP", "TABLE", "TASTE", "TEACH", "TEETH",
	"TEMPO", "TENSE", "TENTH", "THANK", "THEFT", "THEME", "THERE", "THICK", "THIEF", "THING",
	"THINK", "THIRD", "THORN", "THREE", "THREW", "THROW", "THUMB", "TIGER", "TIGHT", "TIMER",
	"TITLE", "TOAST", "TODAY", "TOKEN", "TOPIC", "TORCH", "TOTAL", "TOUCH", "TOUGH", "TOWEL",
	"TOWER", "TRACE", "TRACK", "TRADE", "TRAIL", "TRAIN", "TRAIT", "TRAMP", "TRASH", "TREAT",
	"TREND", "TRIAL", "TRIBE", "TRICK", "TRIED", "TROOP", "TRUCK", "TRULY", "TRUMP", "TRUNK",
	"TRUST", "TRUTH", "TULIP", "TUNER", "TURBO", "TUTOR", "TWICE", "TWIST", "ULTRA", "UMBRA",
	"UNCLE", "UNDER", "UNIFY", "UNION", "UNITY", "UNTIL", "UPPER", "URBAN", "USAGE", "USUAL",
	"VALID", "VALUE", "VALVE", "VAPOR", "VAULT", "VENUE", "VERSE", "VIDEO", "VIGOR", "VILLA",
	"VINYL", "VIOLA", "VIPER", "VIRAL", "VISIT", "VISOR", "VISTA", "VITAL", "VIVID", "VOCAL",
	"VOICE", "VOTER", "VOUCH", "WAGON", "WAIST", "WALTZ", "WATCH", "WATER", "WEAVE", "WEDGE",
	"WHALE", "WHEAT", "WHEEL", "WHERE", "WHICH", "WHILE", "WHITE", "WHOLE", "WHOSE", "WIDOW",
	"WIDTH", "WITCH", "WOMAN", "WORLD", "WORRY", "WORSE", "WORST", "WORTH", "WOULD", "WOUND",
	"WOVEN", "WRIST", "WRITE", "WRONG", "WROTE", "YACHT", "YEARN", "YEAST", "YIELD", "YOUNG",
	"YOUTH", "ZEBRA", "ZESTY",

	// 6-8 letter words
	"ANCHOR", "AURORA", "BALLAD", "BANANA", "BEACON", "BREEZE", "BRIDGE", "BRIGHT", "BRONZE",
	"BUTTER", "CACTUS", "CANVAS", "CASTLE", "CHORUS", "CIRCLE", "CITRUS", "CLOVER", "COBALT",
	"COFFEE", "COMPASS", "COPPER", "COSMOS", "CRATER", "CRYSTAL", "CYMBAL", "DESERT", "DIAMOND",
	"DOLPHIN", "DRAGON", "EMERALD", "ENERGY", "ENIGMA", "FALCON", "FILTER", "FLOWER", "FOREST",
	"FOSSIL", "GALAXY", "GARDEN", "GARNET", "GLACIER", "GOLDEN", "GUITAR", "HARBOR", "HARMONY",
	"HORIZON", "HUNTER", "ICICLE", "INDIGO", "INSECT", "ISLAND", "JAGUAR", "JASMINE", "JOURNEY",
	"JUNGLE", "KERNEL", "KINGDOM", "LAGOON", "LANTERN", "LAUREL", "LEGEND", "LEOPARD", "LIBERTY",
	"MAGNET", "MARBLE", "MEADOW", "MELODY", "MEMORY", "METEOR", "MIRAGE", "MIRROR", "MONARCH",
	"MONKEY", "MORNING", "MOSAIC", "MOTION", "MOUNTAIN", "MYSTIC", "NATURE", "NEBULA", "NECTAR",
	"NIMBUS", "NOODLE", "OCELOT", "OCTAVE", "ORANGE", "ORCHID", "ORIGIN", "OXYGEN", "PADDLE",
	"PALACE", "PANTHER", "PARADE", "PARROT", "PASTEL", "PEBBLE", "PEPPER", "PHOENIX", "PICNIC",
	"PLANET", "PLASMA", "POCKET", "POLISH", "PORTAL", "POTION", "PRAIRIE", "PRISM", "PUZZLE",
	"QUARTZ", "RABBIT", "RADIUS", "RAINBOW", "RAPIDS", "RECORD", "REFLEX", "RHYTHM", "RIBBON",
	"RIDDLE", "ROCKET", "RUBBLE", "SAFARI", "SAFFRON", "SAPPHIRE", "SATURN", "SCARLET", "SCROLL",
	"SEASON", "SECRET", "SHADOW", "SHIELD", "SIGNAL", "SILVER", "SKETCH", "SONATA", "SPARKLE",
	"SPECTRUM", "SPHERE", "SPIRAL", "SPIRIT", "SPRING", "SPROUT", "SQUIRREL", "STARLIGHT", "STATUE",
	"STEREO", "STREAM", "SUMMER", "SUMMIT", "SUNSET", "SYMBOL", "SYSTEM", "TEMPLE", "THUNDER",
	"TIMBER", "TOPAZ", "TORNADO", "TREASURE", "TRUMPET", "TUNNEL", "TURTLE", "TWILIGHT", "UNICORN",
	"VALLEY", "VELVET", "VERTEX", "VIBRANT", "VIOLET", "VISION", "VORTEX", "VOYAGE", "WALNUT",
	"WHISPER", "WILLOW", "WINDOW", "WINTER", "WIZARD", "WONDER", "ZEPHYR", "ZODIAC",
}

// IsQuickWordCandidate returns true in O(1) only if s (trimmed) is 3..8 ASCII alphabetic chars.
func IsQuickWordCandidate(s string) bool {
	s = strings.TrimSpace(s)
	n := len(s)
	if n < 3 || n > GridSize {
		return false
	}
	for i := 0; i < n; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}

// NewWordGridGame generates a fresh 8x8 Word Grid round with 10 target words and 3..5 bonus words.
func NewWordGridGame(chatID int64, rng *rand.Rand) (*WordGridGame, error) {
	if rng == nil {
		rng = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(chatID)))
	}

	words := make([]string, 0, len(curatedDictionary))
	seen := make(map[string]struct{}, len(curatedDictionary))
	for _, w := range curatedDictionary {
		w = strings.ToUpper(strings.TrimSpace(w))
		if len(w) >= 3 && len(w) <= GridSize {
			if _, ok := seen[w]; !ok {
				seen[w] = struct{}{}
				words = append(words, w)
			}
		}
	}

	bonusGoal := MinBonusWordCount + rng.IntN(MaxBonusWordCount-MinBonusWordCount+1)

	for attempt := 0; attempt < MaxPlacementAttempts; attempt++ {
		var grid [GridSize][GridSize]rune
		targets := make(map[string]*PlacedWord, TargetWordCount)
		targetOrder := make([]string, 0, TargetWordCount)
		bonuses := make(map[string]*PlacedWord, bonusGoal)
		bonusOrder := make([]string, 0, bonusGoal)

		shuffled := make([]string, len(words))
		copy(shuffled, words)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

		idx := 0
		for idx < len(shuffled) && len(targets) < TargetWordCount {
			cand := shuffled[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWord(&grid, cand, false, rng); ok {
				targets[cand] = pw
				targetOrder = append(targetOrder, cand)
			}
		}
		if len(targets) < TargetWordCount {
			continue
		}

		for idx < len(shuffled) && len(bonuses) < bonusGoal {
			cand := shuffled[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWord(&grid, cand, true, rng); ok {
				bonuses[cand] = pw
				bonusOrder = append(bonusOrder, cand)
			}
		}
		if len(bonuses) < MinBonusWordCount {
			continue
		}

		for r := 0; r < GridSize; r++ {
			for c := 0; c < GridSize; c++ {
				if grid[r][c] == 0 {
					grid[r][c] = rune('A' + rng.IntN(26))
				}
			}
		}

		return &WordGridGame{
			ChatID:      chatID,
			Grid:        grid,
			TargetWords: targets,
			TargetOrder: targetOrder,
			BonusWords:  bonuses,
			BonusOrder:  bonusOrder,
			Scores:      make(map[int64]*PlayerScore),
		}, nil
	}

	return nil, fmt.Errorf("failed to generate 8x8 word grid after %d attempts", MaxPlacementAttempts)
}

func hasSubstringConflict(word string, maps ...map[string]*PlacedWord) bool {
	for _, m := range maps {
		for existing := range m {
			if existing == word || strings.Contains(existing, word) || strings.Contains(word, existing) {
				return true
			}
		}
	}
	return false
}

func tryPlaceWord(grid *[GridSize][GridSize]rune, word string, isBonus bool, rng *rand.Rand) (*PlacedWord, bool) {
	runes := []rune(word)
	length := len(runes)
	if length < 3 || length > GridSize {
		return nil, false
	}

	dirs := directions8
	rng.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })

	positions := make([][2]int, 0, GridSize*GridSize)
	for r := 0; r < GridSize; r++ {
		for c := 0; c < GridSize; c++ {
			positions = append(positions, [2]int{r, c})
		}
	}
	rng.Shuffle(len(positions), func(i, j int) { positions[i], positions[j] = positions[j], positions[i] })

	for _, pos := range positions {
		r0, c0 := pos[0], pos[1]
		for _, d := range dirs {
			dr, dc := d[0], d[1]
			endR := r0 + (length-1)*dr
			endC := c0 + (length-1)*dc
			if endR < 0 || endR >= GridSize || endC < 0 || endC >= GridSize {
				continue
			}
			fits := true
			for k := 0; k < length; k++ {
				cell := grid[r0+k*dr][c0+k*dc]
				if cell != 0 && cell != runes[k] {
					fits = false
					break
				}
			}
			if !fits {
				continue
			}
			for k := 0; k < length; k++ {
				grid[r0+k*dr][c0+k*dc] = runes[k]
			}
			return &PlacedWord{
				Word:     word,
				Row:      r0,
				Col:      c0,
				StartRow: r0,
				StartCol: c0,
				EndRow:   endR,
				EndCol:   endC,
				DirRow:   dr,
				DirCol:   dc,
				IsBonus:  isBonus,
			}, true
		}
	}
	return nil, false
}

// ValidatePlacedWord validates a normalized guess strictly against the game's placement registry.
// Caller must hold game.mu (or invoke in single-threaded tests).
func ValidatePlacedWord(game *WordGridGame, word, playerName string, playerID int64) GuessOutcome {
	if game == nil || game.Ended {
		return GuessOutcome{Result: GuessInvalid}
	}
	norm := strings.ToUpper(strings.TrimSpace(word))
	if !IsQuickWordCandidate(norm) {
		return GuessOutcome{Result: GuessInvalid}
	}

	if pw, ok := game.TargetWords[norm]; ok {
		if pw.Found {
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm}
		}
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		game.TargetsFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount

		pts := 2
		switch game.TargetsFoundCount {
		case 1:
			pts = 3
		case len(game.TargetWords):
			pts = 5
		}
		pw.Points = pts
		recordPlayerScore(game, playerID, playerName, pts)

		return GuessOutcome{
			Result:       GuessTargetHit,
			Word:         norm,
			Points:       pts,
			TargetsFound: game.TargetsFoundCount,
			TotalTargets: len(game.TargetWords),
			BonusFound:   game.BonusFoundCount,
			TotalBonus:   len(game.BonusWords),
			Completed:    game.TargetsFoundCount >= len(game.TargetWords),
		}
	}

	if pw, ok := game.BonusWords[norm]; ok {
		if pw.Found {
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm}
		}
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		pw.Points = 2
		game.BonusFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount
		recordPlayerScore(game, playerID, playerName, 2)

		return GuessOutcome{
			Result:       GuessBonusHit,
			Word:         norm,
			Points:       2,
			TargetsFound: game.TargetsFoundCount,
			TotalTargets: len(game.TargetWords),
			BonusFound:   game.BonusFoundCount,
			TotalBonus:   len(game.BonusWords),
			Completed:    false,
		}
	}

	return GuessOutcome{Result: GuessInvalid}
}

func recordPlayerScore(game *WordGridGame, userID int64, name string, points int) {
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("User %d", userID)
	}
	entry := game.Scores[userID]
	if entry == nil {
		entry = &PlayerScore{UserID: userID, Name: name}
		game.Scores[userID] = entry
	} else if name != "" {
		entry.Name = name
	}
	entry.Points += points
	entry.WordsFound++
}

// FormatGrid returns a clean monospace 8x8 representation of the board.
func (g *WordGridGame) FormatGrid() string {
	var b strings.Builder
	for r := 0; r < GridSize; r++ {
		if r > 0 {
			b.WriteByte('\n')
		}
		for c := 0; c < GridSize; c++ {
			if c > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(g.Grid[r][c])
		}
	}
	return b.String()
}

// Summary returns a thread-safe RoundSummary snapshot of the current game state.
func (g *WordGridGame) Summary() *RoundSummary {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.SummaryLocked(false)
}

// SummaryLocked builds an immutable RoundSummary snapshot. Caller must hold g.mu.
func (g *WordGridGame) SummaryLocked(timedOut bool) *RoundSummary {
	targetWords := make([]*PlacedWord, 0, len(g.TargetOrder))
	foundTargets := make([]*PlacedWord, 0, g.TargetsFoundCount)
	unfoundTargets := make([]string, 0, len(g.TargetWords))
	for _, w := range g.TargetOrder {
		pw := g.TargetWords[w]
		if pw != nil {
			cp := *pw
			targetWords = append(targetWords, &cp)
			if pw.Found {
				foundTargets = append(foundTargets, &cp)
			} else {
				unfoundTargets = append(unfoundTargets, w)
			}
		} else {
			unfoundTargets = append(unfoundTargets, w)
		}
	}
	sort.Slice(targetWords, func(i, j int) bool {
		if len(targetWords[i].Word) != len(targetWords[j].Word) {
			return len(targetWords[i].Word) < len(targetWords[j].Word)
		}
		return targetWords[i].Word < targetWords[j].Word
	})

	foundBonus := make([]*PlacedWord, 0, g.BonusFoundCount)
	unfoundBonus := make([]string, 0, len(g.BonusWords))
	for _, w := range g.BonusOrder {
		pw := g.BonusWords[w]
		if pw != nil && pw.Found {
			cp := *pw
			foundBonus = append(foundBonus, &cp)
		} else {
			unfoundBonus = append(unfoundBonus, w)
		}
	}

	board := make([]PlayerScore, 0, len(g.Scores))
	for _, ps := range g.Scores {
		if ps != nil {
			board = append(board, *ps)
		}
	}
	sort.Slice(board, func(i, j int) bool {
		if board[i].Points != board[j].Points {
			return board[i].Points > board[j].Points
		}
		if board[i].WordsFound != board[j].WordsFound {
			return board[i].WordsFound > board[j].WordsFound
		}
		return board[i].UserID < board[j].UserID
	})

	return &RoundSummary{
		ChatID:         g.ChatID,
		BoardMessageID: g.BoardMessageID,
		Grid:           g.Grid,
		GridText:       g.FormatGrid(),
		TargetsFound:   g.TargetsFoundCount,
		TotalTargets:   len(g.TargetWords),
		BonusFound:     g.BonusFoundCount,
		TotalBonus:     len(g.BonusWords),
		TargetWords:    targetWords,
		FoundTargets:   foundTargets,
		UnfoundTargets: unfoundTargets,
		FoundBonus:     foundBonus,
		UnfoundBonus:   unfoundBonus,
		Leaderboard:    board,
		TimedOut:       timedOut,
	}
}

// FormatMaskedHints formats target words sorted by length ascending:
// unfound words appear as `<FirstLetter><hyphens> (<len>)` (e.g. `K-- (3)`),
// and found words appear as `✅ WORD`. Bonus words stay hidden during the round.
func (s *RoundSummary) FormatMaskedHints() string {
	if s == nil || len(s.TargetWords) == 0 {
		return ""
	}
	words := make([]*PlacedWord, len(s.TargetWords))
	copy(words, s.TargetWords)
	sort.Slice(words, func(i, j int) bool {
		if len(words[i].Word) != len(words[j].Word) {
			return len(words[i].Word) < len(words[j].Word)
		}
		return words[i].Word < words[j].Word
	})

	lines := make([]string, 0, len(words))
	for _, pw := range words {
		if pw == nil || pw.Word == "" {
			continue
		}
		if pw.Found {
			lines = append(lines, "✅ "+pw.Word)
			continue
		}
		runes := []rune(pw.Word)
		hyphens := ""
		if len(runes) > 1 {
			hyphens = strings.Repeat("-", len(runes)-1)
		}
		lines = append(lines, fmt.Sprintf("%c%s (%d)", runes[0], hyphens, len(runes)))
	}
	return strings.Join(lines, "\n")
}

// FormatMaskedHints returns the masked hint lines for an active WordGridGame.
func (g *WordGridGame) FormatMaskedHints() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	summary := g.SummaryLocked(false)
	g.mu.Unlock()
	return summary.FormatMaskedHints()
}
