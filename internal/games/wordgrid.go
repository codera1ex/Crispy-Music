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
	GridSize               = 8
	HardGridSize           = 10
	MaxGridSize            = 10
	TargetWordCount        = 10
	MinBonusWordCount      = 3
	MaxBonusWordCount      = 5
	MaxPlacementAttempts   = 300
	DefaultRoundTimeout    = 15 * time.Minute
	FinalClueWindow        = 60 * time.Second
	BoardEditInterval      = 1500 * time.Millisecond
	DefaultNewGameCooldown = 30 * time.Second

	BonusWordPoints   = 15
	FirstBloodBonus   = 5
	StreakBonus       = 5
	MaxHintsPerPlayer = 2
)

var (
	ErrGameAlreadyActive = errors.New("word grid round already active")
	ErrMaxHintsReached   = errors.New("maximum hints per round reached")
	ErrNoUnfoundWords    = errors.New("no unfound target words remaining")
)

// CooldownError indicates a new game cannot start until the per-chat cooldown expires.
type CooldownError struct {
	Remaining time.Duration
}

func (e *CooldownError) Error() string {
	return fmt.Sprintf("word grid cooldown active (%s remaining)", e.Remaining.Round(time.Second))
}

// GuessResult classifies a player's word guess against the placement registry.
type GuessResult int

const (
	GuessInvalid GuessResult = iota
	GuessAlreadyFound
	GuessTargetHit
	GuessBonusHit
)

// GuessOutcome describes the result, points breakdown, and rank for a single guess.
type GuessOutcome struct {
	Result            GuessResult
	Word              string
	FoundBy           string
	BasePoints        int
	FirstBlood        bool
	FirstBloodBonus   int
	StreakCount       int
	StreakBonus       int
	Points            int
	PlayerTotalPoints int
	PlayerRank        int
	TargetsFound      int
	TotalTargets      int
	BonusFound        int
	TotalBonus        int
	Completed         bool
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
	UserID          int64
	Name            string
	BasePoints      int
	Points          int
	WordsFound      int
	BonusWordsFound int
	BestStreak      int
}

// WordGridGame holds the per-chat state for an active Word Grid round.
type WordGridGame struct {
	mu                sync.Mutex
	ChatID            int64
	GameID            string
	MemberCount       int
	Difficulty        string
	Category          string
	StartedBy         int64
	StartedAt         time.Time
	Deadline          time.Time
	RoundTimeout      time.Duration
	BoardMessageID    int64
	LastFeedbackMsgID int64
	GridDim           int
	Grid              [MaxGridSize][MaxGridSize]rune
	TargetWords       map[string]*PlacedWord
	TargetOrder       []string
	BonusWords        map[string]*PlacedWord
	BonusOrder        []string
	TargetsFoundCount int
	BonusFoundCount   int
	LastScorerID      int64
	CurrentStreak     int
	FinalMinuteClue   bool
	Scores            map[int64]*PlayerScore
	PlayerHints       map[int64]int
	hintReservations  map[int64]map[int]string
	Ready             bool
	BoardIsText       bool
	Ended             bool

	boardEditTimer   *time.Timer
	lastPhotoEdit    time.Time
	lastMediaRefresh time.Time
	lastGridCmd      time.Time
	prevGridCmd      time.Time
	editSeq          uint64
	dirtyBoard       bool
	inactivityTimer  *time.Timer
	finalClueTimer   *time.Timer
	snapshotTimer    *time.Timer
	lastSnapshotAt   time.Time
	snapshotDirty    bool
	snapshotRevision uint64
	roundEpoch       int64
	onTimeout        func(chatID int64, summary *RoundSummary)
}

// RoundSummary is an immutable snapshot used for final scorecards and board rendering.
type RoundSummary struct {
	ChatID            int64
	GameID            string
	MemberCount       int
	Difficulty        string
	Category          string
	BoardMessageID    int64
	BoardIsText       bool
	EditSeq           uint64
	LastFeedbackMsgID int64
	GridDim           int
	Grid              [MaxGridSize][MaxGridSize]rune
	GridText          string
	TargetsFound      int
	TotalTargets      int
	BonusFound        int
	TotalBonus        int
	FinalMinuteClue   bool
	RoundDuration     time.Duration
	Deadline          time.Time
	TargetWords       []*PlacedWord
	FoundTargets      []*PlacedWord
	UnfoundTargets    []string
	FoundBonus        []*PlacedWord
	UnfoundBonus      []string
	Leaderboard       []PlayerScore
	TimedOut          bool
	RevealAll         bool
	ModeLabel         string
	BoardTheme        string
	NewBadges         map[int64][]BadgeDefinition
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

// WordCategory groups themed uppercase words for a Word Grid round.
type WordCategory struct {
	Name  string
	Words []string
}

var curatedWordCategories = []WordCategory{
	{
		Name: "🐾 Animals & Wildlife",
		Words: []string{
			"BEAR", "WOLF", "LION", "TIGER", "ZEBRA", "OTTER", "KOALA", "PANDA",
			"MOOSE", "BISON", "FOX", "DEER", "SWAN", "SHARK", "WHALE", "SEAL",
			"CRAB", "FROG", "DUCK", "CAMEL", "GECKO", "HYENA", "LEMUR", "BADGER",
			"HIPPO", "RHINO", "SLOTH", "LLAMA", "DINGO", "FERRET", "MARMOT", "JAGUAR",
			"OCELOT", "COUGAR", "COYOTE", "JACKAL", "BOBCAT", "ALPACA", "DONKEY", "HORSE",
			"MONKEY", "BABOON", "GIBBON", "IGUANA", "PYTHON", "COBRA", "VIPER", "TURTLE",
			"WALRUS", "BEAVER", "WEASEL", "GOPHER", "RABBIT", "CHEETAH",
		},
	},
	{
		Name: "🍕 Food & Kitchen",
		Words: []string{
			"PIZZA", "PASTA", "BREAD", "CHEESE", "APPLE", "MANGO", "BERRY", "LEMON",
			"PEACH", "GRAPE", "SALAD", "SOUP", "STEAK", "TACOS", "SUSHI", "CURRY",
			"DONUT", "BAGEL", "TOAST", "HONEY", "SUGAR", "SPICE", "BASIL", "OLIVE",
			"MELON", "ONION", "FLOUR", "CREAM", "BUTTER", "PEPPER", "GARLIC", "GINGER",
			"NOODLE", "WAFFLE", "MUFFIN", "COOKIE", "PRETZEL", "NACHOS", "BURGER", "CHILI",
			"BACON", "OMELET", "YOGURT", "SYRUP", "CARROT", "CELERY", "RADISH", "TOMATO",
			"POTATO", "BANANA", "CHERRY", "APRICOT", "AVOCADO", "CASHEW",
		},
	},
	{
		Name: "🚀 Space & Cosmos",
		Words: []string{
			"MARS", "VENUS", "SATURN", "EARTH", "PLUTO", "COMET", "ORBIT", "SOLAR",
			"LUNAR", "NEBULA", "GALAXY", "ROCKET", "METEOR", "COSMOS", "QUASAR", "PULSAR",
			"ASTRO", "PLANET", "ECLIPSE", "GRAVITY", "CRATER", "PHOTON", "ZENITH", "TITAN",
			"OXYGEN", "URANUS", "JUPITER", "MERCURY", "NEPTUNE", "APOLLO", "CAPSULE", "SHUTTLE",
			"ROVER", "PROBE", "MODULE", "BEACON", "SIGNAL", "RADAR", "VACUUM", "PLASMA",
			"FUSION", "HYDRO", "HELIUM", "CORONA", "FLARE", "AURORA", "PHOBOS", "DEIMOS",
			"EUROPA", "CERES", "VESTA", "TRITON", "CHARON", "HALLEY",
		},
	},
	{
		Name: "🌍 Travel & Places",
		Words: []string{
			"BEACH", "ISLAND", "HOTEL", "TRAIN", "FLIGHT", "HARBOR", "BRIDGE", "CASTLE",
			"TEMPLE", "MUSEUM", "MARKET", "PLAZA", "DESERT", "VALLEY", "CANYON", "ALPINE",
			"SAFARI", "CRUISE", "TICKET", "RESORT", "CABIN", "TOWER", "VILLAGE", "COAST",
			"TRAIL", "VOYAGE", "HOSTEL", "MOTEL", "RUNWAY", "SUBWAY", "FERRY", "YACHT",
			"TUNNEL", "BORDER", "SUMMIT", "GLACIER", "LAGOON", "OASIS", "JUNGLE", "FOREST",
			"MEADOW", "GROTTO", "CLIFF", "FJORD", "MARINA", "PALACE", "SHRINE", "RUINS",
			"BAZAAR", "ARCADE", "GARDEN", "AVENUE", "SQUARE", "HARBOUR",
		},
	},
	{
		Name: "🌿 Nature & Weather",
		Words: []string{
			"HAIL", "SNOW", "WIND", "STORM", "CLOUD", "FROST", "THUNDER", "BREEZE",
			"RIVER", "OCEAN", "FOREST", "JUNGLE", "MEADOW", "LEAF", "BLOOM", "PETAL",
			"ROOT", "CEDAR", "MAPLE", "WILLOW", "FERN", "MOSS", "PEBBLE", "GLACIER",
			"SUNSET", "DAWN", "RAINBOW", "MIST", "SLEET", "GALE", "CYCLONE", "TORNADO",
			"MONSOON", "HUMID", "DROUGHT", "FLOOD", "CREEK", "STREAM", "RAPIDS", "SPRING",
			"GEYSER", "CANYON", "VALLEY", "TIMBER", "ACORN", "POLLEN", "NECTAR", "CLOVER",
			"CACTUS", "ORCHID", "LOTUS", "TULIP", "DAISY", "BAMBOO",
		},
	},
	{
		Name: "⚽ Sports & Games",
		Words: []string{
			"SOCCER", "TENNIS", "HOCKEY", "GOLF", "RUGBY", "BOXING", "CHESS", "POKER",
			"SCORE", "MATCH", "MEDAL", "TROPHY", "COACH", "TEAM", "SERVE", "SPRINT",
			"RELAY", "ARCHERY", "FENCING", "SKATE", "SURF", "BOWL", "DART", "ARENA",
			"TRACK", "FINAL", "LEAGUE", "CRICKET", "SQUASH", "POLO", "ROWING", "DIVING",
			"KARATE", "JUDO", "SUMO", "CYCLING", "SKIING", "CURLING", "BILLIARD", "DOMINO",
			"PUZZLE", "RIDDLE", "TRIVIA", "ARCADE", "ROSTER", "CAPTAIN", "REFEREE", "STADIUM",
			"DERBY", "HURDLE", "DISCUS", "JAVELIN", "PENALTY", "INNING",
		},
	},
	{
		Name: "💻 Tech & Gadgets",
		Words: []string{
			"CODE", "DATA", "CLOUD", "PIXEL", "SERVER", "ROUTER", "MODEM", "CABLE",
			"SCREEN", "MOUSE", "LAPTOP", "TABLET", "PHONE", "DRONE", "ROBOT", "CHIP",
			"LASER", "SENSOR", "BINARY", "SCRIPT", "KERNEL", "MEMORY", "CACHE", "TOKEN",
			"PORTAL", "SIGNAL", "UPLOAD", "FIBER", "CAMERA", "PRINTER", "SCANNER", "WEBCAM",
			"STYLUS", "DONGLE", "SWITCH", "SOCKET", "CIRCUIT", "DIODE", "DRIVER", "PLUGIN",
			"WIDGET", "THREAD", "BUFFER", "PACKET", "PROXY", "DOMAIN", "CRYPTO", "WALLET",
			"BACKUP", "FIREWALL", "DOCKER", "LINUX", "PYTHON", "GOLANG",
		},
	},
	{
		Name: "🎵 Music & Vibes",
		Words: []string{
			"SONG", "BEAT", "TUNE", "CHORD", "NOTE", "TEMPO", "RHYTHM", "MELODY",
			"LYRIC", "VOCAL", "PIANO", "GUITAR", "DRUM", "VIOLIN", "FLUTE", "CELLO",
			"BANJO", "BASS", "JAZZ", "BLUES", "DISCO", "REMIX", "ALBUM", "VINYL",
			"STEREO", "CHORUS", "OCTAVE", "CONCERT", "OPERA", "SONATA", "BALLAD", "WALTZ",
			"TANGO", "SAMBA", "REGGAE", "TECHNO", "INDIE", "ACOUSTIC", "TRUMPET", "CYMBAL",
			"SNARE", "HARP", "ORGAN", "CLARINET", "BASSOON", "UKULELE", "MANDOLIN", "SYNTH",
			"STUDIO", "TRACK", "SINGLE", "ENCORE", "MEDLEY", "CADENCE",
		},
	},
	{
		Name: "🎬 Movies & Cinema",
		Words: []string{
			"FILM", "ACTOR", "DRAMA", "COMEDY", "HORROR", "ACTION", "SCIFI", "THRILLER",
			"SCRIPT", "SCENE", "CAMERA", "LENS", "STUDIO", "SCREEN", "TICKET", "POPCORN",
			"TRAILER", "SEQUEL", "PREQUEL", "REMAKE", "OSCAR", "AWARD", "CREDIT", "STUNT",
			"CAMEO", "EXTRA", "HERO", "VILLAIN", "PLOT", "TWIST", "CLIMAX", "FINALE",
			"POSTER", "REEL", "FOCUS", "FRAME", "ANGLE", "ZOOM", "SPLICE", "DUBBING",
			"FOLEY", "SCORE", "CAST", "CREW", "SET", "PROP", "COSTUME", "MAKEUP",
			"MATINEE", "PREMIERE", "CINEMA", "NOIR", "ANIME", "FANTASY",
		},
	},
	{
		Name: "🏙️ Cities & Countries",
		Words: []string{
			"PARIS", "LONDON", "TOKYO", "ROME", "BERLIN", "MADRID", "LISBON", "VIENNA",
			"PRAGUE", "ATHENS", "CAIRO", "DUBAI", "MUMBAI", "DELHI", "SEOUL", "BEIJING",
			"SYDNEY", "TORONTO", "MIAMI", "BOSTON", "CHICAGO", "SEATTLE", "AUSTIN", "DENVER",
			"BRAZIL", "CANADA", "FRANCE", "SPAIN", "ITALY", "JAPAN", "INDIA", "EGYPT",
			"MEXICO", "PERU", "CHILE", "NORWAY", "SWEDEN", "POLAND", "GREECE", "TURKEY",
			"KENYA", "GHANA", "NEPAL", "THAILAND", "VIETNAM", "IRELAND", "SCOTLAND", "FINLAND",
			"DENMARK", "BELGIUM", "SWISS", "AUSTRIA", "KOREA", "TAIWAN",
		},
	},
	{
		Name: "🦅 Birds & Ocean",
		Words: []string{
			"EAGLE", "HAWK", "FALCON", "OWL", "RAVEN", "CROW", "ROBIN", "SPARROW",
			"FINCH", "WREN", "STORK", "HERON", "CRANE", "PELICAN", "SEAGULL", "PUFFIN",
			"PARROT", "MACAW", "TOUCAN", "PIGEON", "DOVE", "CANARY", "MAGPIE", "OSPREY",
			"CORAL", "REEF", "KELP", "ALGAE", "SQUID", "OCTOPUS", "JELLY", "SHRIMP",
			"PRAWN", "LOBSTER", "OYSTER", "CLAM", "MUSSEL", "SCALLOP", "SALMON", "TROUT",
			"TUNA", "MARLIN", "SWORDFISH", "MANTA", "STINGRAY", "DOLPHIN", "NARWHAL", "BELUGA",
			"ORCA", "MANATEE", "DUGONG", "STARFISH", "URCHIN", "BARNACLE",
		},
	},
	{
		Name: "🏰 Mythology & Fantasy",
		Words: []string{
			"DRAGON", "PHOENIX", "UNICORN", "GRIFFIN", "PEGASUS", "SPHINX", "KRAKEN", "CYCLOPS",
			"TITAN", "GIANT", "ELF", "DWARF", "GNOME", "GOBLIN", "TROLL", "OGRE",
			"WIZARD", "MAGE", "WITCH", "WARLOCK", "SORCERER", "ORACLE", "KNIGHT", "PALADIN",
			"QUEST", "RELIC", "SWORD", "SHIELD", "ARMOR", "HELMET", "CROWN", "THRONE",
			"CASTLE", "DUNGEON", "PORTAL", "RUNE", "SPELL", "POTION", "CHARM", "AMULET",
			"TALISMAN", "SCEPTER", "SCROLL", "PROPHECY", "MYTH", "LEGEND", "FABLE", "HERO",
			"HYDRA", "CENTAUR", "MINOTAUR", "SIREN", "BANSHEE", "VALKYRIE",
		},
	},
	{
		Name: "🧪 Science & Lab",
		Words: []string{
			"ATOM", "PROTON", "NEUTRON", "PHOTON", "QUARK", "ION", "ISOTOPE", "MOLECULE",
			"CARBON", "OXYGEN", "NITROGEN", "SODIUM", "HELIUM", "CALCIUM", "IRON", "COPPER",
			"SILVER", "GOLD", "ZINC", "NEON", "ARGON", "XENON", "RADON", "BORON",
			"SILICON", "SULFUR", "BEAKER", "FLASK", "PIPETTE", "BURETTE", "FUNNEL", "PRISM",
			"OPTICS", "LASER", "MAGNET", "VOLTAGE", "AMPERE", "OHM", "WATT", "JOULE",
			"NEWTON", "KELVIN", "ENZYME", "PROTEIN", "GENOME", "CELL", "TISSUE", "PLASMA",
			"CATALYST", "SOLVENT", "CRYSTAL", "ACID", "ALKALI", "TITRATE",
		},
	},
	{
		Name: "🎨 Art & Colors",
		Words: []string{
			"RED", "BLUE", "GREEN", "YELLOW", "ORANGE", "PURPLE", "VIOLET", "INDIGO",
			"PINK", "BROWN", "BLACK", "WHITE", "GRAY", "SILVER", "GOLD", "BRONZE",
			"CYAN", "MAGENTA", "TEAL", "AQUA", "CORAL", "SALMON", "CRIMSON", "SCARLET",
			"MAROON", "AMBER", "OCHRE", "BEIGE", "IVORY", "CREAM", "OLIVE", "EMERALD",
			"JADE", "COBALT", "NAVY", "LAVENDER", "LILAC", "PLUM", "MAUVE", "CANVAS",
			"BRUSH", "EASEL", "PALETTE", "SKETCH", "PASTEL", "CHARCOAL", "ACRYLIC", "FRESCO",
			"MOSAIC", "MURAL", "STATUE", "SCULPT", "ETCHING", "STUDIO",
		},
	},
	{
		Name: "🚗 Vehicles & Speed",
		Words: []string{
			"CAR", "TRUCK", "VAN", "JEEP", "TAXI", "BUS", "TRAM", "SUBWAY",
			"TRAIN", "METRO", "BIKE", "MOPED", "SCOOTER", "BUGGY", "KART", "SEDAN",
			"COUPE", "WAGON", "ROADSTER", "PICKUP", "TRACTOR", "FORKLIFT", "CRANE", "LOADER",
			"TANKER", "TRAILER", "COACH", "SHUTTLE", "GLIDER", "CHOPPER", "BIPLANE", "JET",
			"ROCKET", "BOAT", "YACHT", "FERRY", "BARGE", "TUGBOAT", "KAYAK", "CANOE",
			"RAFT", "SKIFF", "DINGHY", "CRUISER", "FRIGATE", "TURBO", "NITRO", "PISTON",
			"CLUTCH", "GEARBOX", "AXLE", "CHASSIS", "SPOILER", "RALLY",
		},
	},
}

// WordCategories holds all themed word lists used to generate rounds.
var WordCategories = curatedWordCategories

func init() {
	// Normalize and deduplicate category lists against substring/reverse collisions at startup.
	for i := range WordCategories {
		clean := make([]string, 0, len(WordCategories[i].Words))
		seen := make(map[string]*PlacedWord, len(WordCategories[i].Words))
		for _, w := range WordCategories[i].Words {
			w = strings.ToUpper(strings.TrimSpace(w))
			if !IsQuickWordCandidate(w) {
				continue
			}
			if hasSubstringConflict(w, seen) {
				continue
			}
			seen[w] = &PlacedWord{Word: w}
			clean = append(clean, w)
		}
		WordCategories[i].Words = clean
	}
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

// RoundOptions configures difficulty and enabled categories for a new Word Grid round.
type RoundOptions struct {
	Difficulty        string
	EnabledCategories []string
}

// NewWordGridGame generates a fresh 8x8 Word Grid round from a random category
// with 10 target words and 3..5 optional bonus words.
func NewWordGridGame(chatID int64, rng *rand.Rand) (*WordGridGame, error) {
	return NewWordGridGameWithHistory(chatID, rng, nil, nil)
}

// NewWordGridGameWithHistory generates a round avoiding recentCategories and recentWords when possible.
func NewWordGridGameWithHistory(
	chatID int64,
	rng *rand.Rand,
	recentCategories []string,
	recentWords map[string]struct{},
) (*WordGridGame, error) {
	return NewWordGridGameWithOptions(chatID, rng, recentCategories, recentWords, RoundOptions{Difficulty: DifficultyNormal})
}

// NewWordGridGameWithOptions generates a round respecting difficulty and enabled categories while
// preserving non-repeating history and generator invariants.
func NewWordGridGameWithOptions(
	chatID int64,
	rng *rand.Rand,
	recentCategories []string,
	recentWords map[string]struct{},
	opts RoundOptions,
) (*WordGridGame, error) {
	if rng == nil {
		rng = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(chatID)))
	}

	diff := strings.ToLower(strings.TrimSpace(opts.Difficulty))
	if diff != DifficultyEasy && diff != DifficultyNormal && diff != DifficultyHard {
		diff = DifficultyNormal
	}

	enabledPool := WordCategories
	if len(opts.EnabledCategories) > 0 {
		enabledSet := make(map[string]struct{}, len(opts.EnabledCategories))
		for _, name := range opts.EnabledCategories {
			enabledSet[name] = struct{}{}
		}
		var filtered []WordCategory
		for _, cat := range WordCategories {
			if _, ok := enabledSet[cat.Name]; ok {
				filtered = append(filtered, cat)
			}
		}
		if len(filtered) > 0 {
			enabledPool = filtered
		}
	}

	recentCatSet := make(map[string]struct{}, len(recentCategories))
	for _, c := range recentCategories {
		recentCatSet[c] = struct{}{}
	}
	catPool := make([]WordCategory, 0, len(enabledPool))
	for _, cat := range enabledPool {
		if _, skip := recentCatSet[cat.Name]; !skip {
			catPool = append(catPool, cat)
		}
	}
	if len(catPool) == 0 {
		catPool = enabledPool
	}
	const maxResamples = 5
	for resample := 0; resample < maxResamples; resample++ {
		if game, ok := generateGridForDifficulty(chatID, rng, catPool, recentWords, diff); ok {
			return game, nil
		}
	}

	if diff == DifficultyHard {
		const normalFallbackRetries = 3
		for retry := 0; retry < normalFallbackRetries; retry++ {
			if game, ok := generateGridForDifficulty(chatID, rng, catPool, recentWords, DifficultyNormal); ok {
				return game, nil
			}
		}
	}

	return nil, fmt.Errorf("failed to generate 8x8 word grid after %d attempts", MaxPlacementAttempts)
}

// GridSizeForDifficulty returns 10 for Hard and 8 for Easy/Medium(Normal).
func GridSizeForDifficulty(diff string) int {
	if strings.EqualFold(strings.TrimSpace(diff), DifficultyHard) {
		return HardGridSize
	}
	return GridSize
}

// EffectiveGridSize returns the active grid dimension (8 or 10).
func (s *RoundSummary) EffectiveGridSize() int {
	if s == nil {
		return GridSize
	}
	if s.GridDim == HardGridSize || s.GridDim == GridSize {
		return s.GridDim
	}
	return GridSizeForDifficulty(s.Difficulty)
}

func (g *WordGridGame) effectiveGridSizeLocked() int {
	if g == nil {
		return GridSize
	}
	if g.GridDim == HardGridSize || g.GridDim == GridSize {
		return g.GridDim
	}
	return GridSizeForDifficulty(g.Difficulty)
}

func generateGridForDifficulty(
	chatID int64,
	rng *rand.Rand,
	catPool []WordCategory,
	recentWords map[string]struct{},
	diff string,
) (*WordGridGame, bool) {
	dim := GridSizeForDifficulty(diff)
	allowedDirs := directions8[:]
	if diff == DifficultyEasy {
		allowedDirs = [][2]int{{0, 1}, {1, 0}}
	}

	cat := catPool[rng.IntN(len(catPool))]
	freshWords := make([]string, 0, len(cat.Words))
	fallbackWords := make([]string, 0, len(cat.Words))
	for _, w := range cat.Words {
		if len(recentWords) > 0 {
			if _, used := recentWords[w]; used {
				fallbackWords = append(fallbackWords, w)
				continue
			}
		}
		freshWords = append(freshWords, w)
	}

	bonusGoal := MinBonusWordCount + rng.IntN(MaxBonusWordCount-MinBonusWordCount+1)

	for attempt := 0; attempt < MaxPlacementAttempts; attempt++ {
		var grid [MaxGridSize][MaxGridSize]rune
		targets := make(map[string]*PlacedWord, TargetWordCount)
		targetOrder := make([]string, 0, TargetWordCount)
		bonuses := make(map[string]*PlacedWord, bonusGoal)
		bonusOrder := make([]string, 0, bonusGoal)

		shuffledFresh := make([]string, len(freshWords))
		copy(shuffledFresh, freshWords)
		rng.Shuffle(len(shuffledFresh), func(i, j int) { shuffledFresh[i], shuffledFresh[j] = shuffledFresh[j], shuffledFresh[i] })

		shuffledFallback := make([]string, len(fallbackWords))
		copy(shuffledFallback, fallbackWords)
		rng.Shuffle(len(shuffledFallback), func(i, j int) { shuffledFallback[i], shuffledFallback[j] = shuffledFallback[j], shuffledFallback[i] })

		ordered := append(shuffledFresh, shuffledFallback...)
		if diff == DifficultyEasy {
			sort.SliceStable(ordered, func(i, j int) bool {
				li, lj := len(ordered[i]) <= 5, len(ordered[j]) <= 5
				return li && !lj
			})
		} else if diff == DifficultyHard {
			sort.SliceStable(ordered, func(i, j int) bool {
				li, lj := len(ordered[i]) >= 5, len(ordered[j]) >= 5
				return li && !lj
			})
		}

		idx := 0
		for idx < len(ordered) && len(targets) < TargetWordCount {
			cand := ordered[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWordDirsDim(&grid, dim, cand, false, rng, allowedDirs); ok {
				targets[cand] = pw
				targetOrder = append(targetOrder, cand)
			}
		}
		if len(targets) < TargetWordCount {
			continue
		}

		for idx < len(ordered) && len(bonuses) < bonusGoal {
			cand := ordered[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWordDirsDim(&grid, dim, cand, true, rng, allowedDirs); ok {
				bonuses[cand] = pw
				bonusOrder = append(bonusOrder, cand)
			}
		}
		if len(bonuses) < MinBonusWordCount {
			continue
		}

		for r := 0; r < dim; r++ {
			for c := 0; c < dim; c++ {
				if grid[r][c] == 0 {
					grid[r][c] = rune('A' + rng.IntN(26))
				}
			}
		}

		now := time.Now()
		return &WordGridGame{
			PlayerHints: make(map[int64]int),
			ChatID:      chatID,
			GameID:      fmt.Sprintf("%d-%d", chatID, now.UnixNano()),
			Difficulty:  diff,
			GridDim:     dim,
			Category:    cat.Name,
			StartedAt:   now,
			Grid:        grid,
			TargetWords: targets,
			TargetOrder: targetOrder,
			BonusWords:  bonuses,
			BonusOrder:  bonusOrder,
			Scores:      make(map[int64]*PlayerScore),
		}, true
	}

	return nil, false
}

func reverseWord(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

func hasSubstringConflict(word string, maps ...map[string]*PlacedWord) bool {
	rev := reverseWord(word)
	for _, m := range maps {
		for existing := range m {
			if existing == word || existing == rev ||
				strings.Contains(existing, word) || strings.Contains(word, existing) ||
				strings.Contains(existing, rev) || strings.Contains(rev, existing) {
				return true
			}
		}
	}
	return false
}

func tryPlaceWord(grid *[MaxGridSize][MaxGridSize]rune, word string, isBonus bool, rng *rand.Rand) (*PlacedWord, bool) {
	return tryPlaceWordDirs(grid, word, isBonus, rng, directions8[:])
}

func tryPlaceWordDirs(grid *[MaxGridSize][MaxGridSize]rune, word string, isBonus bool, rng *rand.Rand, allowedDirs [][2]int) (*PlacedWord, bool) {
	return tryPlaceWordDirsDim(grid, GridSize, word, isBonus, rng, allowedDirs)
}

func tryPlaceWordDirsDim(grid *[MaxGridSize][MaxGridSize]rune, dim int, word string, isBonus bool, rng *rand.Rand, allowedDirs [][2]int) (*PlacedWord, bool) {
	runes := []rune(word)
	length := len(runes)
	if length < 3 || length > dim || len(allowedDirs) == 0 {
		return nil, false
	}

	dirs := make([][2]int, len(allowedDirs))
	copy(dirs, allowedDirs)
	rng.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })

	positions := make([][2]int, 0, dim*dim)
	for r := 0; r < dim; r++ {
		for c := 0; c < dim; c++ {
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
			if endR < 0 || endR >= dim || endC < 0 || endC >= dim {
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

// ScoreWordMatch computes the deterministic point value for a matched word across all game modes.
func ScoreWordMatch(word string, isBonus bool, combo int) int {
	_ = word
	base := 2
	if isBonus {
		base = BonusWordPoints
	}
	if combo >= 2 {
		base += StreakBonus
	}
	return base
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
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm, FoundBy: pw.FoundBy}
		}
		isFirstBlood := game.TargetsFoundCount == 0 && game.BonusFoundCount == 0
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		game.TargetsFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount

		fbBonus := 0
		if isFirstBlood {
			fbBonus = FirstBloodBonus
		}
		streakCount, streakBonus := advanceStreakLocked(game, playerID)
		basePts := 2
		switch game.TargetsFoundCount {
		case 1:
			basePts = 3
		case len(game.TargetWords):
			basePts = 5
		}
		totalPts := ScoreWordMatch(norm, false, streakCount) + (basePts - 2) + fbBonus
		pw.Points = totalPts
		recordPlayerScore(game, playerID, playerName, basePts, totalPts, false)
		playerPts, playerRank := playerStatsLocked(game, playerID)

		return GuessOutcome{
			Result:            GuessTargetHit,
			Word:              norm,
			BasePoints:        basePts,
			FirstBlood:        isFirstBlood,
			FirstBloodBonus:   fbBonus,
			StreakCount:       streakCount,
			StreakBonus:       streakBonus,
			Points:            totalPts,
			PlayerTotalPoints: playerPts,
			PlayerRank:        playerRank,
			TargetsFound:      game.TargetsFoundCount,
			TotalTargets:      len(game.TargetWords),
			BonusFound:        game.BonusFoundCount,
			TotalBonus:        len(game.BonusWords),
			Completed:         game.TargetsFoundCount >= len(game.TargetWords),
		}
	}

	if pw, ok := game.BonusWords[norm]; ok {
		if pw.Found {
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm, FoundBy: pw.FoundBy}
		}
		isFirstBlood := game.TargetsFoundCount == 0 && game.BonusFoundCount == 0
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		game.BonusFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount

		basePts := BonusWordPoints
		fbBonus := 0
		if isFirstBlood {
			fbBonus = FirstBloodBonus
		}
		streakCount, streakBonus := advanceStreakLocked(game, playerID)
		totalPts := ScoreWordMatch(norm, true, streakCount) + fbBonus
		pw.Points = totalPts
		recordPlayerScore(game, playerID, playerName, basePts, totalPts, true)
		playerPts, playerRank := playerStatsLocked(game, playerID)

		return GuessOutcome{
			Result:            GuessBonusHit,
			Word:              norm,
			BasePoints:        basePts,
			FirstBlood:        isFirstBlood,
			FirstBloodBonus:   fbBonus,
			StreakCount:       streakCount,
			StreakBonus:       streakBonus,
			Points:            totalPts,
			PlayerTotalPoints: playerPts,
			PlayerRank:        playerRank,
			TargetsFound:      game.TargetsFoundCount,
			TotalTargets:      len(game.TargetWords),
			BonusFound:        game.BonusFoundCount,
			TotalBonus:        len(game.BonusWords),
			Completed:         false,
		}
	}

	return GuessOutcome{Result: GuessInvalid}
}

func advanceStreakLocked(game *WordGridGame, playerID int64) (streakCount, bonus int) {
	if playerID <= 0 {
		game.LastScorerID = 0
		game.CurrentStreak = 0
		return 0, 0
	}
	if game.LastScorerID == playerID {
		game.CurrentStreak++
	} else {
		game.LastScorerID = playerID
		game.CurrentStreak = 1
	}
	if game.CurrentStreak >= 2 {
		return game.CurrentStreak, StreakBonus
	}
	return game.CurrentStreak, 0
}

func recordPlayerScore(game *WordGridGame, userID int64, name string, basePoints, totalPoints int, isBonus bool) {
	if userID <= 0 {
		return
	}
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
	entry.BasePoints += basePoints
	entry.Points += totalPoints
	if game.CurrentStreak > entry.BestStreak {
		entry.BestStreak = game.CurrentStreak
	}
	if isBonus {
		entry.BonusWordsFound++
	} else {
		entry.WordsFound++
	}
}

func sortedLeaderboardLocked(scores map[int64]*PlayerScore) []PlayerScore {
	board := make([]PlayerScore, 0, len(scores))
	for _, ps := range scores {
		if ps != nil {
			board = append(board, *ps)
		}
	}
	sort.Slice(board, func(i, j int) bool {
		if board[i].Points != board[j].Points {
			return board[i].Points > board[j].Points
		}
		ti := board[i].WordsFound + board[i].BonusWordsFound
		tj := board[j].WordsFound + board[j].BonusWordsFound
		if ti != tj {
			return ti > tj
		}
		return board[i].UserID < board[j].UserID
	})
	return board
}

func playerStatsLocked(game *WordGridGame, userID int64) (points, rank int) {
	board := sortedLeaderboardLocked(game.Scores)
	for i, ps := range board {
		if ps.UserID == userID {
			return ps.Points, i + 1
		}
	}
	return 0, 0
}

// FormatGrid returns a clean monospace 8x8 representation of the board.
func (g *WordGridGame) FormatGrid() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.formatGridLocked()
}

func (g *WordGridGame) formatGridLocked() string {
	var b strings.Builder
	dim := g.effectiveGridSizeLocked()
	for r := 0; r < dim; r++ {
		if r > 0 {
			b.WriteByte('\n')
		}
		for c := 0; c < dim; c++ {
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

	var dur time.Duration
	if !g.StartedAt.IsZero() {
		dur = time.Since(g.StartedAt)
	}

	return &RoundSummary{
		ChatID:            g.ChatID,
		GameID:            g.GameID,
		MemberCount:       g.MemberCount,
		Difficulty:        g.Difficulty,
		GridDim:           g.effectiveGridSizeLocked(),
		Category:          g.Category,
		BoardMessageID:    g.BoardMessageID,
		BoardIsText:       g.BoardIsText,
		EditSeq:           g.editSeq,
		LastFeedbackMsgID: g.LastFeedbackMsgID,
		Grid:              g.Grid,
		GridText:          g.formatGridLocked(),
		TargetsFound:      g.TargetsFoundCount,
		TotalTargets:      len(g.TargetWords),
		BonusFound:        g.BonusFoundCount,
		TotalBonus:        len(g.BonusWords),
		FinalMinuteClue:   g.FinalMinuteClue,
		RoundDuration:     dur,
		Deadline:          g.Deadline,
		TargetWords:       targetWords,
		FoundTargets:      foundTargets,
		UnfoundTargets:    unfoundTargets,
		FoundBonus:        foundBonus,
		UnfoundBonus:      unfoundBonus,
		Leaderboard:       sortedLeaderboardLocked(g.Scores),
		TimedOut:          timedOut,
	}
}

// FormatMaskedHints formats target words sorted by length ascending:
// unfound words appear as `<FirstLetter><hyphens> (<len>)` (or `<FirstLetter><hyphens><LastLetter> (<len>)`
// when FinalMinuteClue is active and len >= 4), and found words appear as `✅ WORD`.
// Bonus words stay hidden during the round.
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
		if s.FinalMinuteClue && len(runes) >= 4 {
			hyphens := strings.Repeat("-", len(runes)-2)
			lines = append(lines, fmt.Sprintf("%c%s%c (%d)", runes[0], hyphens, runes[len(runes)-1], len(runes)))
			continue
		}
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

// CoinRules configures anti-farming gates and BasePoints->Coin conversion.
type CoinRules struct {
	PointsPerCoin       int64
	RoundCoinCap        int64
	MinRewardPlayers    int
	MinPlayerBasePoints int
	MinGroupMembers     int
}

// PlayerCoinPayout represents a qualified player's calculated coin reward for a round.
type PlayerCoinPayout struct {
	UserID          int64
	Name            string
	BasePoints      int
	WordsFound      int
	BonusWordsFound int
	Coins           int64
}

// CoinEligibility reports whether a round passes anti-farming gates and each qualified player's coin payout.
type CoinEligibility struct {
	Eligible         bool
	Reason           string
	QualifiedPlayers int
	Payouts          []PlayerCoinPayout
}

// CalculateRoundCoinPayouts evaluates anti-farming gates (group size, qualified players >= MinPlayerBasePoints,
// and BasePoints-only conversion excluding FirstBlood and Streak bonuses).
func CalculateRoundCoinPayouts(summary *RoundSummary, rules CoinRules) CoinEligibility {
	if summary == nil {
		return CoinEligibility{Reason: "no round summary"}
	}
	if rules.PointsPerCoin <= 0 {
		rules.PointsPerCoin = 5
	}
	if rules.RoundCoinCap <= 0 {
		rules.RoundCoinCap = 10
	}
	if rules.MinRewardPlayers <= 0 {
		rules.MinRewardPlayers = 2
	}
	if rules.MinPlayerBasePoints <= 0 {
		rules.MinPlayerBasePoints = 5
	}
	if rules.MinGroupMembers <= 0 {
		rules.MinGroupMembers = 5
	}

	if strings.EqualFold(summary.Difficulty, DifficultyEasy) {
		return CoinEligibility{
			Reason: "Easy difficulty rounds are not coin-eligible",
		}
	}

	if summary.MemberCount < rules.MinGroupMembers {
		return CoinEligibility{
			Reason: fmt.Sprintf("Coins require %d+ group members", rules.MinGroupMembers),
		}
	}

	var payouts []PlayerCoinPayout
	qualified := 0
	for _, ps := range summary.Leaderboard {
		if ps.UserID <= 0 || ps.BasePoints < rules.MinPlayerBasePoints {
			continue
		}
		qualified++
		coins := int64(ps.BasePoints) / rules.PointsPerCoin
		if coins > rules.RoundCoinCap {
			coins = rules.RoundCoinCap
		}
		if coins <= 0 {
			continue
		}
		payouts = append(payouts, PlayerCoinPayout{
			UserID:          ps.UserID,
			Name:            ps.Name,
			BasePoints:      ps.BasePoints,
			WordsFound:      ps.WordsFound,
			BonusWordsFound: ps.BonusWordsFound,
			Coins:           coins,
		})
	}

	if qualified < rules.MinRewardPlayers {
		return CoinEligibility{
			QualifiedPlayers: qualified,
			Reason:           fmt.Sprintf("Coins require %d+ players with %d+ base pts", rules.MinRewardPlayers, rules.MinPlayerBasePoints),
		}
	}
	if len(payouts) == 0 {
		return CoinEligibility{
			QualifiedPlayers: qualified,
			Reason:           "No coins earned this round",
		}
	}
	return CoinEligibility{
		Eligible:         true,
		QualifiedPlayers: qualified,
		Payouts:          payouts,
	}
}

// SnapshotLocked builds a persistable ActiveGameSnapshot. Caller must hold g.mu.
func (g *WordGridGame) SnapshotLocked() ActiveGameSnapshot {
	g.snapshotRevision++
	if g.roundEpoch == 0 {
		g.roundEpoch = g.StartedAt.UnixNano()
	}
	dim := g.effectiveGridSizeLocked()
	rows := make([]string, dim)
	for r := 0; r < dim; r++ {
		rows[r] = string(g.Grid[r][:])
	}

	targets := make([]PlacedWord, 0, len(g.TargetOrder))
	for _, w := range g.TargetOrder {
		if pw := g.TargetWords[w]; pw != nil {
			targets = append(targets, *pw)
		}
	}
	bonuses := make([]PlacedWord, 0, len(g.BonusOrder))
	for _, w := range g.BonusOrder {
		if pw := g.BonusWords[w]; pw != nil {
			bonuses = append(bonuses, *pw)
		}
	}
	scores := make([]PlayerScore, 0, len(g.Scores))
	for _, ps := range g.Scores {
		if ps != nil {
			scores = append(scores, *ps)
		}
	}
	var hintsCopy map[int64]int
	if len(g.PlayerHints) > 0 {
		hintsCopy = make(map[int64]int, len(g.PlayerHints))
		for uid, cnt := range g.PlayerHints {
			hintsCopy[uid] = cnt
		}
	}

	deadline := g.Deadline
	if deadline.IsZero() {
		timeout := g.RoundTimeout
		if timeout <= 0 {
			timeout = DefaultRoundTimeout
		}
		deadline = time.Now().Add(timeout)
	}

	return ActiveGameSnapshot{
		RoundEpoch: g.roundEpoch, Revision: g.snapshotRevision,
		GameID:            g.GameID,
		ChatID:            g.ChatID,
		BoardMessageID:    g.BoardMessageID,
		BoardIsText:       g.BoardIsText,
		StartedBy:         g.StartedBy,
		MemberCount:       g.MemberCount,
		Difficulty:        g.Difficulty,
		Grid:              rows,
		TargetWords:       targets,
		TargetOrder:       append([]string(nil), g.TargetOrder...),
		BonusWords:        bonuses,
		BonusOrder:        append([]string(nil), g.BonusOrder...),
		TargetsFoundCount: g.TargetsFoundCount,
		BonusFoundCount:   g.BonusFoundCount,
		LastScorerID:      g.LastScorerID,
		CurrentStreak:     g.CurrentStreak,
		FinalMinuteClue:   g.FinalMinuteClue,
		Scores:            scores,
		PlayerHints:       hintsCopy,
		EditSeq:           g.editSeq,
		Category:          g.Category,
		StartedAt:         g.StartedAt,
		Deadline:          deadline,
		ExpiresAt:         deadline.Add(10 * time.Minute),
	}
}

// GameFromSnapshot reconstructs an in-memory WordGridGame from a persisted ActiveGameSnapshot.
func GameFromSnapshot(snap ActiveGameSnapshot) *WordGridGame {
	var grid [MaxGridSize][MaxGridSize]rune
	dim := snap.GridDim
	if dim != HardGridSize && dim != GridSize {
		if len(snap.Grid) == HardGridSize {
			dim = HardGridSize
		} else {
			dim = GridSizeForDifficulty(snap.Difficulty)
		}
	}
	for r := 0; r < dim && r < len(snap.Grid); r++ {
		runes := []rune(snap.Grid[r])
		for c := 0; c < dim && c < len(runes); c++ {
			grid[r][c] = runes[c]
		}
	}

	targets := make(map[string]*PlacedWord, len(snap.TargetWords))
	for i := range snap.TargetWords {
		pw := snap.TargetWords[i]
		cp := pw
		targets[cp.Word] = &cp
	}
	bonuses := make(map[string]*PlacedWord, len(snap.BonusWords))
	for i := range snap.BonusWords {
		pw := snap.BonusWords[i]
		cp := pw
		bonuses[cp.Word] = &cp
	}
	scores := make(map[int64]*PlayerScore, len(snap.Scores))
	for i := range snap.Scores {
		ps := snap.Scores[i]
		cp := ps
		scores[cp.UserID] = &cp
	}
	hints := make(map[int64]int, len(snap.PlayerHints))
	for uid, cnt := range snap.PlayerHints {
		hints[uid] = cnt
	}

	diff := snap.Difficulty
	if diff == "" {
		diff = DifficultyNormal
	}

	return &WordGridGame{
		ChatID:            snap.ChatID,
		GameID:            snap.GameID,
		MemberCount:       snap.MemberCount,
		Difficulty:        diff,
		GridDim:           dim,
		Category:          snap.Category,
		StartedBy:         snap.StartedBy,
		StartedAt:         snap.StartedAt,
		Deadline:          snap.Deadline,
		BoardMessageID:    snap.BoardMessageID,
		BoardIsText:       snap.BoardIsText,
		Grid:              grid,
		TargetWords:       targets,
		TargetOrder:       append([]string(nil), snap.TargetOrder...),
		BonusWords:        bonuses,
		BonusOrder:        append([]string(nil), snap.BonusOrder...),
		TargetsFoundCount: snap.TargetsFoundCount,
		BonusFoundCount:   snap.BonusFoundCount,
		LastScorerID:      snap.LastScorerID,
		CurrentStreak:     snap.CurrentStreak,
		FinalMinuteClue:   snap.FinalMinuteClue,
		Scores:            scores,
		PlayerHints:       hints,
		Ready:             snap.BoardMessageID != 0,
		editSeq:           snap.EditSeq,
		snapshotRevision:  snap.Revision, roundEpoch: snap.RoundEpoch,
	}
}
