package store

import (
	"slices"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
)

func newTestDB() *Database {
	return &Database{
		chatCache:     room.NewCache[*Chats](20 * time.Minute),
		userCache:     room.NewCache[*Users](20 * time.Minute),
		authCache:     room.NewCache[[]int64](20 * time.Minute),
		langCache:     room.NewCache[string](20 * time.Minute),
		loggerCache:   room.NewCache[bool](20 * time.Minute),
		forceSubCache: room.NewCache[*ForceSubSettings](20 * time.Minute),
		blChatsCache:  room.NewCache[[]int64](20 * time.Minute),
		blUsersCache:  room.NewCache[[]int64](20 * time.Minute),
	}
}

func TestDatabaseCacheHits(t *testing.T) {
	db := newTestDB()

	// Language Cache Hit
	db.langCache.Set(toKey(101), "hi")
	lang, err := db.GetLanguage(101)
	if err != nil || lang != "hi" {
		t.Fatalf("expected lang 'hi', got '%s' (err: %v)", lang, err)
	}

	// Logger Status Cache Hit
	db.loggerCache.Set("logger", true)
	if !db.GetLoggerStatus() {
		t.Fatalf("expected logger status true")
	}

	// Blacklist Chats Cache Hit
	db.blChatsCache.Set("bl_chats", []int64{1001, 1002})
	blChats := db.GetBlacklistedChats()
	if len(blChats) != 2 || blChats[0] != 1001 {
		t.Fatalf("unexpected blacklisted chats: %v", blChats)
	}
	if !db.IsBlacklistedChat(1001) {
		t.Fatalf("expected chat 1001 to be blacklisted")
	}
	if db.IsBlacklistedChat(9999) {
		t.Fatalf("expected chat 9999 NOT to be blacklisted")
	}

	// Blacklist Users Cache Hit
	db.blUsersCache.Set("bl_users", []int64{5001})
	blUsers := db.GetBlacklistedUsers()
	if len(blUsers) != 1 || blUsers[0] != 5001 {
		t.Fatalf("unexpected blacklisted users: %v", blUsers)
	}
	if !db.IsBlacklistedUser(5001) {
		t.Fatalf("expected user 5001 to be blacklisted")
	}

	// User Exist Cache Hit
	db.userCache.Set(toKey(2001), &Users{ID: 2001})
	exists, err := db.IsUserExist(2001)
	if err != nil || !exists {
		t.Fatalf("expected user 2001 to exist")
	}

	// Auth Users Cache Hit
	db.authCache.Set(toKey(3001), []int64{7001, 7002})
	auths := db.GetAuthUsers(3001)
	if len(auths) != 2 || auths[0] != 7001 {
		t.Fatalf("unexpected auth users: %v", auths)
	}

	// Chat Cache Hits
	chatObj := &Chats{
		ID:        3001,
		AdminPlay: true,
		AdminMode: "admin_only",
		CmdDelete: true,
	}
	db.chatCache.Set(toKey(3001), chatObj)

	if !db.GetPlayMode(3001) {
		t.Fatalf("expected admin_play true")
	}
	if db.GetAdminMode(3001) != "admin_only" {
		t.Fatalf("expected admin_mode admin_only")
	}
	if !db.GetCmdDelete(3001) {
		t.Fatalf("expected cmd_delete true")
	}

	settings, err := db.GetChatSettings(3001)
	if err != nil || settings == nil {
		t.Fatalf("expected PM chat settings, got err: %v, settings: %+v", err, settings)
	}
	if !settings.RestrictedPlay {
		t.Fatalf("expected RestrictedPlay true for PM chat")
	}
}

func TestPlaylistUtils(t *testing.T) {
	songs := []Song{
		{URL: "https://example.com/s1", Name: "Song 1", TrackID: "id1", Duration: 100, Platform: "youtube"},
		{URL: "https://example.com/s2", Name: "Song 2", TrackID: "id2", Duration: 200, Platform: "spotify"},
	}

	tracks := ConvertSongsToTracks(songs)
	if len(tracks) != 2 {
		t.Fatalf("expected 2 tracks, got %d", len(tracks))
	}
	if tracks[0].Url != "https://example.com/s1" || tracks[0].Title != "Song 1" {
		t.Fatalf("unexpected converted track 0: %v", tracks[0])
	}

	id1 := generateUniquePlaylistID()
	id2 := generateUniquePlaylistID()
	if id1 == "" || id2 == "" || id1 == id2 {
		t.Fatalf("generateUniquePlaylistID generated invalid or duplicate IDs: %s, %s", id1, id2)
	}
}

func TestForceSubStoreDefaultsAndNormalization(t *testing.T) {
	db := newTestDB()
	def := db.GetForceSubSettings()
	if def.Enabled {
		t.Fatalf("expected ForceSubSettings.Enabled to default to false, got true")
	}

	if err := db.SetForceSubSettings(ForceSubSettings{
		Enabled:      true,
		Channel:      "@pplitsme",
		ChannelID:    -1001234567890,
		ChannelTitle: "Melody Updates",
		InviteLink:   "https://t.me/pplitsme",
	}); err != nil {
		t.Fatalf("SetForceSubSettings failed: %v", err)
	}

	got := db.GetForceSubSettings()
	if !got.Enabled || got.Channel != "@pplitsme" || got.ChannelID != -1001234567890 {
		t.Fatalf("unexpected ForceSubSettings: %+v", got)
	}

	cases := []struct {
		raw       string
		wantCanon string
		wantID    int64
		wantErr   bool
	}{
		{raw: "@pplitsme", wantCanon: "@pplitsme"},
		{raw: "https://t.me/pplitsme", wantCanon: "@pplitsme"},
		{raw: "-1009876543210", wantCanon: "-1009876543210", wantID: -1009876543210},
		{raw: "https://t.me/+abcdef", wantErr: true},
		{raw: "123456", wantErr: true},
		{raw: "", wantErr: true},
	}
	for _, tc := range cases {
		canon, _, id, _, err := NormalizeForceSubTarget(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("NormalizeForceSubTarget(%q) err=%v wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && (canon != tc.wantCanon || id != tc.wantID) {
			t.Fatalf("NormalizeForceSubTarget(%q) = (%q, %d), want (%q, %d)", tc.raw, canon, id, tc.wantCanon, tc.wantID)
		}
	}
}

func TestEntityCountDeduplicationAndDeleteChat(t *testing.T) {
	groups := FilterUniqueGroupIDs([]int64{-1002, 0, 50, -1001, -1002, -999}, -999)
	if !slices.Equal(groups, []int64{-1002, -1001}) {
		t.Fatalf("unexpected filtered groups: %v", groups)
	}

	users := FilterUniqueUserIDs([]int64{0, -1001, 42, 7, 42, 999}, 999)
	if !slices.Equal(users, []int64{7, 42}) {
		t.Fatalf("unexpected filtered users: %v", users)
	}

	db := newTestDB()
	db.chatCache.Set(toKey(-100123), &Chats{ID: -100123})
	if err := db.DeleteChat(-100123); err != nil {
		t.Fatalf("DeleteChat failed: %v", err)
	}
	if _, ok := db.chatCache.Get(toKey(-100123)); ok {
		t.Fatalf("expected DeleteChat to evict chat from cache")
	}
}

func TestNilDatabaseReadGuards(t *testing.T) {
	var nilDB *Database
	if chats, err := nilDB.GetAllChats(); err != nil || chats != nil {
		t.Fatalf("expected nil, nil from nilDB.GetAllChats, got %v, %v", chats, err)
	}
	if users, err := nilDB.GetAllUsers(); err != nil || users != nil {
		t.Fatalf("expected nil, nil from nilDB.GetAllUsers, got %v, %v", users, err)
	}
	if plists, err := nilDB.GetUserPlaylists(42); err != nil || plists != nil {
		t.Fatalf("expected nil, nil from nilDB.GetUserPlaylists, got %v, %v", plists, err)
	}

	emptyDB := &Database{}
	if plists, err := emptyDB.GetUserPlaylists(42); err != nil || plists != nil {
		t.Fatalf("expected nil, nil from emptyDB.GetUserPlaylists, got %v, %v", plists, err)
	}
}
