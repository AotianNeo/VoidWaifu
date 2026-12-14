package compat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// World Info insertion positions matching SillyTavern conventions.
const (
	WorldPositionBeforeChar = 0
	WorldPositionAfterChar  = 1
	WorldPositionANTop      = 2
	WorldPositionANBottom   = 3
	WorldPositionAtDepth    = 4
	WorldPositionEMTop      = 5
	WorldPositionEMBottom   = 6
)

// Selective secondary-key evaluation modes matching SillyTavern world-info.js.
const (
	SelectiveLogicAndAny = 0
	SelectiveLogicNotAll = 1
	SelectiveLogicNotAny = 2
	SelectiveLogicAndAll = 3
)

// WorldInfoBook represents a SillyTavern lorebook (worlds/*.json) or V2/V3 character_book.
type WorldInfoBook struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	ScanDepth   *int              `json:"scan_depth,omitempty"`
	TokenBudget *int              `json:"token_budget,omitempty"`
	Entries     []*WorldInfoEntry `json:"entries"`
	Extensions  map[string]any    `json:"extensions,omitempty"`
}

// WorldInfoEntry represents a normalized lorebook entry compatible with both SillyTavern and Character Card V2/V3.
type WorldInfoEntry struct {
	UID             int            `json:"uid"`
	Key             []string       `json:"key"`
	KeySecondary    []string       `json:"keysecondary"`
	Comment         string         `json:"comment"`
	Content         string         `json:"content"`
	Constant        bool           `json:"constant"`
	Selective       bool           `json:"selective"`
	SelectiveLogic  int            `json:"selectiveLogic"`
	Order           int            `json:"order"`
	Position        int            `json:"position"`
	Disable         bool           `json:"disable"`
	Depth           int            `json:"depth"`
	Role            *int           `json:"role"`
	Probability     int            `json:"probability"`
	UseProbability  bool           `json:"useProbability"`
	ScanDepth       *int           `json:"scanDepth"`
	CaseSensitive   *bool          `json:"caseSensitive"`
	MatchWholeWords *bool          `json:"matchWholeWords"`
	DisplayIndex    int            `json:"displayIndex"`
	Group           string         `json:"group,omitempty"`
	Extensions      map[string]any `json:"extensions,omitempty"`
}

// WorldScanOptions configures lorebook scanning against recent chat messages.
type WorldScanOptions struct {
	ScanDepth       int
	TokenBudget     int
	CaseSensitive   bool
	MatchWholeWords bool
}

// WorldScanMatch represents a triggered lorebook entry ready for prompt injection.
type WorldScanMatch struct {
	BookName   string          `json:"book_name"`
	Entry      *WorldInfoEntry `json:"entry"`
	MatchedKey string          `json:"matched_key"`
	Tokens     int             `json:"tokens"`
}

// WorldStore manages SillyTavern-compatible world info files under dirs.Worlds.
type WorldStore struct {
	dirs *UserDirectories
}

// NewWorldStore constructs a WorldStore backed by dirs.Worlds.
func NewWorldStore(dirs *UserDirectories) *WorldStore {
	return &WorldStore{dirs: dirs}
}

// List returns sorted world info book names (without the .json extension).
func (s *WorldStore) List() ([]string, error) {
	entries, err := os.ReadDir(s.dirs.Worlds)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			names = append(names, name[:len(name)-len(".json")])
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names, nil
}

// Get loads and parses a single world info book by name (with or without .json).
func (s *WorldStore) Get(name string) (*WorldInfoBook, error) {
	fullPath, cleanName, err := s.worldFilePath(name)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	return ParseWorldBookJSON(raw, cleanName)
}

// Save writes a world info book atomically in SillyTavern's native worlds/*.json format.
func (s *WorldStore) Save(name string, book *WorldInfoBook) error {
	if book == nil {
		return errors.New("world info book is nil")
	}
	fullPath, cleanName, err := s.worldFilePath(name)
	if err != nil {
		return err
	}

	entriesMap := make(map[string]any, len(book.Entries))
	for idx, e := range book.Entries {
		if e == nil {
			continue
		}
		uid := e.UID
		key := strconv.Itoa(uid)
		if _, dup := entriesMap[key]; dup {
			key = strconv.Itoa(idx)
			uid = idx
		}
		keys := e.Key
		if keys == nil {
			keys = []string{}
		}
		secKeys := e.KeySecondary
		if secKeys == nil {
			secKeys = []string{}
		}
		entryObj := map[string]any{
			"uid":             uid,
			"key":             keys,
			"keysecondary":    secKeys,
			"comment":         e.Comment,
			"content":         e.Content,
			"constant":        e.Constant,
			"selective":       e.Selective,
			"selectiveLogic":  e.SelectiveLogic,
			"order":           e.Order,
			"position":        e.Position,
			"disable":         e.Disable,
			"displayIndex":    e.DisplayIndex,
			"depth":           e.Depth,
			"role":            e.Role,
			"probability":     e.Probability,
			"useProbability":  e.UseProbability,
			"scanDepth":       e.ScanDepth,
			"caseSensitive":   e.CaseSensitive,
			"matchWholeWords": e.MatchWholeWords,
			"group":           e.Group,
		}
		if len(e.Extensions) > 0 {
			entryObj["extensions"] = e.Extensions
		}
		entriesMap[key] = entryObj
	}

	out := map[string]any{
		"name":    book.Name,
		"entries": entriesMap,
	}
	if out["name"] == "" {
		out["name"] = cleanName
	}
	if book.Description != "" {
		out["description"] = book.Description
	}
	if book.ScanDepth != nil {
		out["scan_depth"] = *book.ScanDepth
	}
	if book.TokenBudget != nil {
		out["token_budget"] = *book.TokenBudget
	}
	if len(book.Extensions) > 0 {
		out["extensions"] = book.Extensions
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal world info %q: %w", cleanName, err)
	}
	return WriteFileAtomic(fullPath, data, 0o644)
}

// Delete removes a world info JSON file from dirs.Worlds.
func (s *WorldStore) Delete(name string) error {
	fullPath, _, err := s.worldFilePath(name)
	if err != nil {
		return err
	}
	return os.Remove(fullPath)
}

func (s *WorldStore) worldFilePath(name string) (string, string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", "", errors.New("world info name is empty")
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", "", fmt.Errorf("invalid world info name: %q", name)
	}
	stem := trimmed
	if strings.HasSuffix(strings.ToLower(stem), ".json") {
		stem = stem[:len(stem)-len(".json")]
	}
	cleanStem := SanitizeFilename(stem)
	if cleanStem == "" {
		return "", "", fmt.Errorf("invalid world info name: %q", name)
	}
	fullPath := filepath.Join(s.dirs.Worlds, cleanStem+".json")
	if !IsPathUnderParent(s.dirs.Worlds, fullPath) || fullPath == s.dirs.Worlds {
		return "", "", fmt.Errorf("world info path escapes storage root: %q", name)
	}
	return fullPath, cleanStem, nil
}

// ToCharacterBookMap converts a WorldInfoBook to Character Card V2/V3 character_book JSON structure.
func (b *WorldInfoBook) ToCharacterBookMap() map[string]any {
	if b == nil {
		return nil
	}
	arr := make([]map[string]any, 0, len(b.Entries))
	for _, e := range b.Entries {
		if e == nil {
			continue
		}
		keys := e.Key
		if keys == nil {
			keys = []string{}
		}
		secKeys := e.KeySecondary
		if secKeys == nil {
			secKeys = []string{}
		}
		posStr := "before_char"
		if e.Position == WorldPositionAfterChar {
			posStr = "after_char"
		}
		ext := deepCloneMap(e.Extensions)
		ext["position"] = e.Position
		ext["selectiveLogic"] = e.SelectiveLogic
		ext["depth"] = e.Depth
		ext["role"] = e.Role
		ext["probability"] = e.Probability
		ext["useProbability"] = e.UseProbability
		ext["display_index"] = e.DisplayIndex
		if e.ScanDepth != nil {
			ext["scan_depth"] = *e.ScanDepth
		}
		if e.CaseSensitive != nil {
			ext["case_sensitive"] = *e.CaseSensitive
		}
		if e.MatchWholeWords != nil {
			ext["match_whole_words"] = *e.MatchWholeWords
		}
		if e.Group != "" {
			ext["group"] = e.Group
		}
		item := map[string]any{
			"id":              e.UID,
			"keys":            keys,
			"secondary_keys":  secKeys,
			"comment":         e.Comment,
			"content":         e.Content,
			"constant":        e.Constant,
			"selective":       e.Selective,
			"insertion_order": e.Order,
			"enabled":         !e.Disable,
			"position":        posStr,
			"extensions":      ext,
		}
		if e.CaseSensitive != nil {
			item["case_sensitive"] = *e.CaseSensitive
		}
		arr = append(arr, item)
	}

	out := map[string]any{
		"name":    b.Name,
		"entries": arr,
	}
	if b.Description != "" {
		out["description"] = b.Description
	}
	if b.ScanDepth != nil {
		out["scan_depth"] = *b.ScanDepth
	}
	if b.TokenBudget != nil {
		out["token_budget"] = *b.TokenBudget
	}
	if len(b.Extensions) > 0 {
		out["extensions"] = b.Extensions
	}
	return out
}

// ParseWorldBookJSON parses both SillyTavern worlds/*.json (object-keyed entries) and
// Character Card V2/V3 character_book (array-based entries) into a normalized WorldInfoBook.
func ParseWorldBookJSON(raw []byte, fallbackName string) (*WorldInfoBook, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("empty or null world info JSON")
	}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse world info JSON: %w", err)
	}

	book := &WorldInfoBook{
		Name:    fallbackName,
		Entries: make([]*WorldInfoEntry, 0),
	}

	if v, ok := doc["name"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
			book.Name = s
		}
	}
	if v, ok := doc["description"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			book.Description = s
		}
	}
	if v, ok := doc["scan_depth"]; ok {
		book.ScanDepth = parseOptionalIntRaw(v)
	}
	if v, ok := doc["token_budget"]; ok {
		book.TokenBudget = parseOptionalIntRaw(v)
	}
	if v, ok := doc["extensions"]; ok {
		var ext map[string]any
		if json.Unmarshal(v, &ext) == nil && ext != nil {
			book.Extensions = ext
		}
	}

	entriesRaw, hasEntries := doc["entries"]
	if !hasEntries {
		return book, nil
	}
	entriesTrimmed := bytes.TrimSpace(entriesRaw)
	if len(entriesTrimmed) == 0 || bytes.Equal(entriesTrimmed, []byte("null")) {
		return book, nil
	}

	switch entriesTrimmed[0] {
	case '{':
		var entryMap map[string]json.RawMessage
		if err := json.Unmarshal(entriesTrimmed, &entryMap); err != nil {
			return nil, fmt.Errorf("parse world info entries map: %w", err)
		}
		for mapKey, entryBytes := range entryMap {
			fallbackUID := 0
			if parsedKey, err := strconv.Atoi(mapKey); err == nil {
				fallbackUID = parsedKey
			}
			entry, err := parseWorldInfoEntry(entryBytes, fallbackUID)
			if err != nil {
				continue
			}
			book.Entries = append(book.Entries, entry)
		}
		sort.SliceStable(book.Entries, func(i, j int) bool {
			if book.Entries[i].DisplayIndex != book.Entries[j].DisplayIndex {
				return book.Entries[i].DisplayIndex < book.Entries[j].DisplayIndex
			}
			return book.Entries[i].UID < book.Entries[j].UID
		})
	case '[':
		var entrySlice []json.RawMessage
		if err := json.Unmarshal(entriesTrimmed, &entrySlice); err != nil {
			return nil, fmt.Errorf("parse world info entries array: %w", err)
		}
		for idx, entryBytes := range entrySlice {
			entry, err := parseWorldInfoEntry(entryBytes, idx)
			if err != nil {
				continue
			}
			book.Entries = append(book.Entries, entry)
		}
	default:
		return nil, errors.New("world info entries field must be an object or array")
	}

	return book, nil
}

func parseWorldInfoEntry(raw []byte, fallbackUID int) (*WorldInfoEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("null entry")
	}

	var m map[string]any
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, err
	}
	ext, _ := m["extensions"].(map[string]any)

	entry := &WorldInfoEntry{
		UID:          fallbackUID,
		Key:          []string{},
		KeySecondary: []string{},
		Order:        100,
		Position:     WorldPositionBeforeChar,
		Depth:        4,
		Probability:  100,
		DisplayIndex: fallbackUID,
	}

	if v, ok := anyToInt(m["uid"]); ok {
		entry.UID = v
	} else if v, ok := anyToInt(m["id"]); ok {
		entry.UID = v
	}

	if keys := anyToStringSlice(m["key"]); len(keys) > 0 {
		entry.Key = keys
	} else if keys := anyToStringSlice(m["keys"]); len(keys) > 0 {
		entry.Key = keys
	}

	if sec := anyToStringSlice(m["keysecondary"]); len(sec) > 0 {
		entry.KeySecondary = sec
	} else if sec := anyToStringSlice(m["secondary_keys"]); len(sec) > 0 {
		entry.KeySecondary = sec
	}

	if s, ok := m["comment"].(string); ok && s != "" {
		entry.Comment = s
	} else if s, ok := m["name"].(string); ok {
		entry.Comment = s
	}

	if s, ok := m["content"].(string); ok {
		entry.Content = s
	}

	if b, ok := m["constant"].(bool); ok {
		entry.Constant = b
	}
	if b, ok := m["selective"].(bool); ok {
		entry.Selective = b
	}

	if v, ok := anyToInt(m["selectiveLogic"]); ok {
		entry.SelectiveLogic = v
	} else if ext != nil {
		if v, ok := anyToInt(ext["selectiveLogic"]); ok {
			entry.SelectiveLogic = v
		}
	}

	if v, ok := anyToInt(m["order"]); ok {
		entry.Order = v
	} else if v, ok := anyToInt(m["insertion_order"]); ok {
		entry.Order = v
	} else if v, ok := anyToInt(m["priority"]); ok {
		entry.Order = v
	}

	entry.Position = parseWorldPosition(m["position"], ext)

	if b, ok := m["disable"].(bool); ok {
		entry.Disable = b
	} else if b, ok := m["enabled"].(bool); ok {
		entry.Disable = !b
	}

	if v, ok := anyToInt(m["depth"]); ok {
		entry.Depth = v
	} else if ext != nil {
		if v, ok := anyToInt(ext["depth"]); ok {
			entry.Depth = v
		}
	}

	entry.Role = parseWorldRole(m["role"])
	if entry.Role == nil && ext != nil {
		entry.Role = parseWorldRole(ext["role"])
	}

	if v, ok := anyToInt(m["probability"]); ok {
		entry.Probability = v
	} else if ext != nil {
		if v, ok := anyToInt(ext["probability"]); ok {
			entry.Probability = v
		}
	}

	if b, ok := m["useProbability"].(bool); ok {
		entry.UseProbability = b
	} else if ext != nil {
		if b, ok := ext["useProbability"].(bool); ok {
			entry.UseProbability = b
		}
	}

	entry.ScanDepth = anyToOptionalInt(m["scanDepth"])
	if entry.ScanDepth == nil {
		entry.ScanDepth = anyToOptionalInt(m["scan_depth"])
	}
	if entry.ScanDepth == nil && ext != nil {
		entry.ScanDepth = anyToOptionalInt(ext["scan_depth"])
	}

	entry.CaseSensitive = anyToOptionalBool(m["caseSensitive"])
	if entry.CaseSensitive == nil {
		entry.CaseSensitive = anyToOptionalBool(m["case_sensitive"])
	}
	if entry.CaseSensitive == nil && ext != nil {
		entry.CaseSensitive = anyToOptionalBool(ext["case_sensitive"])
	}

	entry.MatchWholeWords = anyToOptionalBool(m["matchWholeWords"])
	if entry.MatchWholeWords == nil {
		entry.MatchWholeWords = anyToOptionalBool(m["match_whole_words"])
	}
	if entry.MatchWholeWords == nil && ext != nil {
		entry.MatchWholeWords = anyToOptionalBool(ext["match_whole_words"])
	}

	if v, ok := anyToInt(m["displayIndex"]); ok {
		entry.DisplayIndex = v
	} else if ext != nil {
		if v, ok := anyToInt(ext["display_index"]); ok {
			entry.DisplayIndex = v
		}
	}

	if s, ok := m["group"].(string); ok {
		entry.Group = s
	} else if ext != nil {
		if s, ok := ext["group"].(string); ok {
			entry.Group = s
		}
	}

	if len(ext) > 0 {
		entry.Extensions = deepCloneMap(ext)
	}

	return entry, nil
}

func parseWorldPosition(val any, ext map[string]any) int {
	if v, ok := anyToInt(val); ok {
		return v
	}
	if ext != nil {
		if v, ok := anyToInt(ext["position"]); ok {
			return v
		}
	}
	if s, ok := val.(string); ok {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "before_char", "before":
			return WorldPositionBeforeChar
		case "after_char", "after":
			return WorldPositionAfterChar
		case "antop", "an_top":
			return WorldPositionANTop
		case "anbottom", "an_bottom":
			return WorldPositionANBottom
		case "at_depth", "atdepth", "depth":
			return WorldPositionAtDepth
		case "emtop", "em_top":
			return WorldPositionEMTop
		case "embottom", "em_bottom":
			return WorldPositionEMBottom
		}
	}
	return WorldPositionBeforeChar
}

func parseWorldRole(val any) *int {
	if val == nil {
		return nil
	}
	if v, ok := anyToInt(val); ok {
		return &v
	}
	if s, ok := val.(string); ok {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "system":
			v := 0
			return &v
		case "user":
			v := 1
			return &v
		case "assistant", "model":
			v := 2
			return &v
		}
	}
	return nil
}

// ScanWorldInfo evaluates all provided lorebooks against recentTexts and returns triggered matches
// ordered by insertion priority (Order descending, tie-broken by UID ascending) within TokenBudget.
func ScanWorldInfo(books []*WorldInfoBook, recentTexts []string, opts WorldScanOptions) []WorldScanMatch {
	defaultDepth := opts.ScanDepth
	if defaultDepth <= 0 {
		defaultDepth = 4
	}

	haystackCache := make(map[int]string, 4)
	getHaystack := func(depth int) string {
		if depth <= 0 {
			depth = defaultDepth
		}
		if cached, ok := haystackCache[depth]; ok {
			return cached
		}
		start := len(recentTexts) - depth
		if start < 0 {
			start = 0
		}
		joined := strings.Join(recentTexts[start:], "\n")
		haystackCache[depth] = joined
		return joined
	}

	candidates := make([]WorldScanMatch, 0)
	for _, book := range books {
		if book == nil {
			continue
		}
		bookDepth := defaultDepth
		if book.ScanDepth != nil && *book.ScanDepth > 0 {
			bookDepth = *book.ScanDepth
		}

		for _, entry := range book.Entries {
			if entry == nil || entry.Disable || entry.Content == "" {
				continue
			}

			// Evaluate probability gate
			if entry.UseProbability {
				if entry.Probability <= 0 {
					continue
				}
				if entry.Probability < 100 && rand.IntN(100) >= entry.Probability {
					continue
				}
			}

			entryDepth := bookDepth
			if entry.ScanDepth != nil && *entry.ScanDepth > 0 {
				entryDepth = *entry.ScanDepth
			}

			caseSensitive := opts.CaseSensitive
			if entry.CaseSensitive != nil {
				caseSensitive = *entry.CaseSensitive
			}

			matchWholeWords := opts.MatchWholeWords
			if entry.MatchWholeWords != nil {
				matchWholeWords = *entry.MatchWholeWords
			}

			haystack := getHaystack(entryDepth)

			var matchedKey string
			if entry.Constant {
				matchedKey = "<constant>"
			} else {
				var ok bool
				matchedKey, ok = matchAnyKey(entry.Key, haystack, caseSensitive, matchWholeWords)
				if !ok {
					continue
				}

				if entry.Selective {
					secKeys := nonEmptyStrings(entry.KeySecondary)
					if len(secKeys) > 0 && !evalSelectiveKeys(secKeys, entry.SelectiveLogic, haystack, caseSensitive, matchWholeWords) {
						continue
					}
				}
			}

			tokens := len(entry.Content) / 4
			if tokens == 0 && len(entry.Content) > 0 {
				tokens = 1
			}

			candidates = append(candidates, WorldScanMatch{
				BookName:   book.Name,
				Entry:      entry,
				MatchedKey: matchedKey,
				Tokens:     tokens,
			})
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Entry.Order != candidates[j].Entry.Order {
			return candidates[i].Entry.Order > candidates[j].Entry.Order
		}
		if candidates[i].Entry.UID != candidates[j].Entry.UID {
			return candidates[i].Entry.UID < candidates[j].Entry.UID
		}
		return candidates[i].BookName < candidates[j].BookName
	})

	if opts.TokenBudget <= 0 {
		return candidates
	}

	selected := make([]WorldScanMatch, 0, len(candidates))
	usedTokens := 0
	for _, m := range candidates {
		if usedTokens+m.Tokens > opts.TokenBudget {
			continue
		}
		usedTokens += m.Tokens
		selected = append(selected, m)
	}
	return selected
}

func nonEmptyStrings(items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func matchAnyKey(keys []string, haystack string, caseSensitive, matchWholeWords bool) (string, bool) {
	for _, rawKey := range keys {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			continue
		}
		if matchSingleKey(k, haystack, caseSensitive, matchWholeWords) {
			return k, true
		}
	}
	return "", false
}

func evalSelectiveKeys(secKeys []string, logic int, haystack string, caseSensitive, matchWholeWords bool) bool {
	matched := 0
	for _, k := range secKeys {
		if matchSingleKey(k, haystack, caseSensitive, matchWholeWords) {
			matched++
		}
	}
	switch logic {
	case SelectiveLogicAndAny:
		return matched > 0
	case SelectiveLogicNotAll:
		return matched < len(secKeys)
	case SelectiveLogicNotAny:
		return matched == 0
	case SelectiveLogicAndAll:
		return matched == len(secKeys)
	default:
		return matched > 0
	}
}

func matchSingleKey(key, haystack string, caseSensitive, matchWholeWords bool) bool {
	if re, isRegex := parseRegexKey(key); isRegex {
		if re != nil {
			return re.MatchString(haystack)
		}
	}

	if matchWholeWords {
		prefix := ""
		if !caseSensitive {
			prefix = "(?i)"
		}
		pattern := prefix + `(?:^|\W)` + regexp.QuoteMeta(key) + `(?:\W|$)`
		re, err := regexp.Compile(pattern)
		if err == nil {
			return re.MatchString(haystack)
		}
	}

	if caseSensitive {
		return strings.Contains(haystack, key)
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(key))
}

func parseRegexKey(key string) (*regexp.Regexp, bool) {
	if len(key) < 2 || key[0] != '/' {
		return nil, false
	}
	lastSlash := strings.LastIndexByte(key, '/')
	if lastSlash <= 0 {
		return nil, false
	}
	pattern := key[1:lastSlash]
	flags := key[lastSlash+1:]
	if pattern == "" {
		return nil, false
	}
	var inlineFlags strings.Builder
	for i := 0; i < len(flags); i++ {
		switch flags[i] {
		case 'i', 'm', 's':
			inlineFlags.WriteByte(flags[i])
		case 'g', 'u', 'v', 'd', 'y':
			// Valid JavaScript regex flags ignored in Go RE2 matching.
		default:
			return nil, false
		}
	}
	expr := pattern
	if inlineFlags.Len() > 0 {
		expr = "(?" + inlineFlags.String() + ")" + pattern
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, false
	}
	return re, true
}

func parseOptionalIntRaw(raw json.RawMessage) *int {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return nil
	}
	return anyToOptionalInt(v)
}

func anyToOptionalInt(v any) *int {
	if i, ok := anyToInt(v); ok {
		return &i
	}
	return nil
}

func anyToInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i), true
		}
		if f, err := t.Float64(); err == nil {
			return int(f), true
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		if i, err := strconv.Atoi(s); err == nil {
			return i, true
		}
	}
	return 0, false
}

func anyToOptionalBool(v any) *bool {
	if v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func anyToStringSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		out := make([]string, len(t))
		copy(out, t)
		return out
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		parts := strings.Split(t, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}

func deepCloneMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var dst map[string]any
	if err := json.Unmarshal(b, &dst); err != nil || dst == nil {
		return map[string]any{}
	}
	return dst
}
