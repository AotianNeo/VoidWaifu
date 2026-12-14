package compat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
)

const (
	maxImportCardBytes = 16 * 1024 * 1024
	maxThumbWidth      = 240
	maxThumbHeight     = 360
)

// CharacterCard represents a SillyTavern Character Card (V1, V2, or V3).
type CharacterCard struct {
	Avatar             string         `json:"avatar"`
	Name               string         `json:"name"`
	Description        string         `json:"description"`
	Personality        string         `json:"personality"`
	Scenario           string         `json:"scenario"`
	FirstMes           string         `json:"first_mes"`
	MesExample         string         `json:"mes_example"`
	CreatorNotes       string         `json:"creator_notes,omitempty"`
	SystemPrompt       string         `json:"system_prompt,omitempty"`
	PostHistoryInstr   string         `json:"post_history_instructions,omitempty"`
	AlternateGreetings []string       `json:"alternate_greetings,omitempty"`
	Tags               []string       `json:"tags,omitempty"`
	Creator            string         `json:"creator,omitempty"`
	CharacterVersion   string         `json:"character_version,omitempty"`
	Spec               string         `json:"spec,omitempty"`
	SpecVersion        string         `json:"spec_version,omitempty"`
	CreateDate         string         `json:"create_date,omitempty"`
	Chat               string         `json:"chat,omitempty"`
	DateAdded          int64          `json:"date_added,omitempty"`
	DateLastChat       int64          `json:"date_last_chat,omitempty"`
	ChatSize           int64          `json:"chat_size,omitempty"`
	FileSize           int64          `json:"file_size,omitempty"`
	CharacterBook      *WorldInfoBook `json:"character_book,omitempty"`
	Extensions         map[string]any `json:"extensions,omitempty"`
	Raw                map[string]any `json:"-"`
}

type cachedCharacter struct {
	mtimeNano int64
	size      int64
	card      *CharacterCard
}

// CharacterStore manages SillyTavern PNG character cards with parallel parsing, L1 caching, and thumbnails.
type CharacterStore struct {
	dirs *UserDirectories

	cacheMu sync.RWMutex
	cache   map[string]cachedCharacter

	thumbLocksMu sync.Mutex
	thumbLocks   map[string]*sync.Mutex
}

// NewCharacterStore creates a CharacterStore backed by dirs.Characters and dirs.Thumbnails.
func NewCharacterStore(dirs *UserDirectories) *CharacterStore {
	return &CharacterStore{
		dirs:       dirs,
		cache:      make(map[string]cachedCharacter),
		thumbLocks: make(map[string]*sync.Mutex),
	}
}

// List scans dirs.Characters in parallel, using an (mtime, size) L1 cache for sub-millisecond warm reads.
func (s *CharacterStore) List() ([]*CharacterCard, error) {
	entries, err := os.ReadDir(s.dirs.Characters)
	if err != nil {
		if os.IsNotExist(err) {
			return []*CharacterCard{}, nil
		}
		return nil, err
	}

	type fileJob struct {
		name      string
		path      string
		mtimeNano int64
		size      int64
	}

	present := make(map[string]struct{}, len(entries))
	results := make([]*CharacterCard, 0, len(entries))
	misses := make([]fileJob, 0)

	s.cacheMu.RLock()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".png") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		present[name] = struct{}{}
		mtimeNano := info.ModTime().UnixNano()
		size := info.Size()

		if cached, ok := s.cache[name]; ok && cached.mtimeNano == mtimeNano && cached.size == size {
			results = append(results, cloneCharacterCard(cached.card))
			continue
		}

		fullPath := filepath.Join(s.dirs.Characters, name)
		if !IsPathUnderParent(s.dirs.Characters, fullPath) {
			continue
		}
		misses = append(misses, fileJob{
			name:      name,
			path:      fullPath,
			mtimeNano: mtimeNano,
			size:      size,
		})
	}
	s.cacheMu.RUnlock()

	if len(misses) > 0 {
		workers := runtime.NumCPU() * 2
		if workers > 16 {
			workers = 16
		}
		if workers < 1 {
			workers = 1
		}
		if workers > len(misses) {
			workers = len(misses)
		}

		jobsCh := make(chan fileJob, len(misses))
		for _, job := range misses {
			jobsCh <- job
		}
		close(jobsCh)

		type parsedItem struct {
			job  fileJob
			card *CharacterCard
		}
		parsedCh := make(chan parsedItem, len(misses))

		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for job := range jobsCh {
					card, err := s.loadCharacterFromFile(job.name, job.path, job.mtimeNano, job.size)
					if err != nil {
						continue
					}
					parsedCh <- parsedItem{job: job, card: card}
				}
			}()
		}
		wg.Wait()
		close(parsedCh)

		s.cacheMu.Lock()
		for item := range parsedCh {
			s.cache[item.job.name] = cachedCharacter{
				mtimeNano: item.job.mtimeNano,
				size:      item.job.size,
				card:      item.card,
			}
			results = append(results, cloneCharacterCard(item.card))
		}
		for cachedName := range s.cache {
			if _, exists := present[cachedName]; !exists {
				delete(s.cache, cachedName)
			}
		}
		s.cacheMu.Unlock()
	} else {
		// Prune removed files from cache when all existing files were hits.
		s.cacheMu.RLock()
		needsPrune := len(s.cache) != len(present)
		s.cacheMu.RUnlock()
		if needsPrune {
			s.cacheMu.Lock()
			for cachedName := range s.cache {
				if _, exists := present[cachedName]; !exists {
					delete(s.cache, cachedName)
				}
			}
			s.cacheMu.Unlock()
		}
	}

	sort.Slice(results, func(i, j int) bool {
		ni := strings.ToLower(results[i].Name)
		nj := strings.ToLower(results[j].Name)
		if ni != nj {
			return ni < nj
		}
		return strings.ToLower(results[i].Avatar) < strings.ToLower(results[j].Avatar)
	})

	return results, nil
}

// Get resolves a character card by exact avatar filename ("Seraphina.png"), stem ("Seraphina"),
// or case-insensitive character Name match.
func (s *CharacterStore) Get(avatarOrName string) (*CharacterCard, error) {
	query := strings.TrimSpace(avatarOrName)
	if query == "" {
		return nil, errors.New("character identifier is empty")
	}
	if strings.ContainsAny(query, "/\\") || query == "." || query == ".." {
		return nil, fmt.Errorf("invalid character identifier: %q", avatarOrName)
	}

	// Fast path: direct filename lookup under dirs.Characters.
	candidates := []string{query}
	if !strings.HasSuffix(strings.ToLower(query), ".png") {
		candidates = append(candidates, query+".png")
	}
	for _, cand := range candidates {
		fullPath := filepath.Join(s.dirs.Characters, cand)
		if !IsPathUnderParent(s.dirs.Characters, fullPath) || fullPath == s.dirs.Characters {
			return nil, fmt.Errorf("character path escapes storage root: %q", avatarOrName)
		}
		info, err := os.Stat(fullPath)
		if err != nil || info.IsDir() {
			continue
		}
		return s.loadCachedOrDisk(cand, fullPath, info)
	}

	// Fallback: case-insensitive match on avatar, stem, or character Name via cached List().
	cards, err := s.List()
	if err != nil {
		return nil, err
	}
	queryStem := strings.TrimSuffix(query, filepath.Ext(query))
	for _, c := range cards {
		if strings.EqualFold(c.Avatar, query) {
			return c, nil
		}
	}
	for _, c := range cards {
		stem := strings.TrimSuffix(c.Avatar, filepath.Ext(c.Avatar))
		if strings.EqualFold(stem, queryStem) {
			return c, nil
		}
	}
	for _, c := range cards {
		if strings.EqualFold(c.Name, query) {
			return c, nil
		}
	}
	return nil, fmt.Errorf("character %q: %w", avatarOrName, os.ErrNotExist)
}

// Save creates or updates a character PNG card on disk while preserving unknown V2/V3 fields.
// If pngImage is nil and an existing PNG exists, the card JSON is spliced into the existing image;
// otherwise a crisp 256x256 obsidian gradient placeholder PNG is generated in pure Go.
func (s *CharacterStore) Save(card *CharacterCard, pngImage []byte) (*CharacterCard, error) {
	if card == nil {
		return nil, errors.New("character card is nil")
	}

	avatar, targetPath, err := s.resolveSaveAvatarPath(card)
	if err != nil {
		return nil, err
	}

	// Load existing raw metadata if caller did not supply card.Raw so unknown fields are preserved.
	var baseRaw map[string]any
	if card.Raw != nil {
		baseRaw = deepCloneMap(card.Raw)
	} else if existingBytes, err := ParsePNGCardFile(targetPath); err == nil {
		_ = json.Unmarshal(existingBytes, &baseRaw)
	}
	if baseRaw == nil {
		baseRaw = map[string]any{}
	}

	name := strings.TrimSpace(card.Name)
	if name == "" {
		name = strings.TrimSuffix(avatar, filepath.Ext(avatar))
	}
	createDate := card.CreateDate
	if createDate == "" {
		if existingDate, ok := baseRaw["create_date"].(string); ok && existingDate != "" {
			createDate = existingDate
		} else {
			createDate = HumanizedDateTime(time.Now())
		}
	}

	spec := strings.TrimSpace(card.Spec)
	specVersion := strings.TrimSpace(card.SpecVersion)
	if spec == "" {
		spec = "chara_card_v2"
	}
	if specVersion == "" {
		if strings.EqualFold(spec, "chara_card_v3") {
			specVersion = "3.0"
		} else {
			specVersion = "2.0"
		}
	}

	tags := card.Tags
	if tags == nil {
		tags = []string{}
	}
	altGreetings := card.AlternateGreetings
	if altGreetings == nil {
		altGreetings = []string{}
	}

	// Mirror top-level V1 fields for universal SillyTavern compatibility.
	baseRaw["name"] = name
	baseRaw["description"] = card.Description
	baseRaw["personality"] = card.Personality
	baseRaw["scenario"] = card.Scenario
	baseRaw["first_mes"] = card.FirstMes
	baseRaw["mes_example"] = card.MesExample
	baseRaw["creatorcomment"] = card.CreatorNotes
	baseRaw["avatar"] = avatar
	baseRaw["chat"] = card.Chat
	baseRaw["create_date"] = createDate
	baseRaw["tags"] = tags
	baseRaw["spec"] = spec
	baseRaw["spec_version"] = specVersion

	// Preserve unknown fields inside nested V2/V3 data object.
	dataMap, _ := baseRaw["data"].(map[string]any)
	if dataMap == nil {
		dataMap = map[string]any{}
	}
	dataMap["name"] = name
	dataMap["description"] = card.Description
	dataMap["personality"] = card.Personality
	dataMap["scenario"] = card.Scenario
	dataMap["first_mes"] = card.FirstMes
	dataMap["mes_example"] = card.MesExample
	dataMap["creator_notes"] = card.CreatorNotes
	dataMap["system_prompt"] = card.SystemPrompt
	dataMap["post_history_instructions"] = card.PostHistoryInstr
	dataMap["alternate_greetings"] = altGreetings
	dataMap["tags"] = tags
	dataMap["creator"] = card.Creator
	dataMap["character_version"] = card.CharacterVersion

	if card.Extensions != nil {
		dataMap["extensions"] = deepCloneMap(card.Extensions)
	} else if _, exists := dataMap["extensions"]; !exists {
		dataMap["extensions"] = map[string]any{}
	}
	if card.CharacterBook != nil {
		dataMap["character_book"] = card.CharacterBook.ToCharacterBookMap()
	}
	baseRaw["data"] = dataMap

	cardJSON, err := json.Marshal(baseRaw)
	if err != nil {
		return nil, fmt.Errorf("marshal character card JSON: %w", err)
	}

	var basePNG []byte
	imageReplaced := false
	if len(pngImage) > 0 {
		if len(pngImage) > maxImportCardBytes {
			return nil, fmt.Errorf("character PNG exceeds maximum size of %d bytes", maxImportCardBytes)
		}
		if len(pngImage) < 8 || !bytes.Equal(pngImage[:8], pngSignature) {
			return nil, errors.New("invalid PNG signature")
		}
		basePNG = pngImage
		imageReplaced = true
	} else if existingPNG, err := os.ReadFile(targetPath); err == nil && len(existingPNG) >= 8 && bytes.Equal(existingPNG[:8], pngSignature) {
		basePNG = existingPNG
	} else {
		basePNG, err = generatePlaceholderPNG(256, 256)
		if err != nil {
			return nil, fmt.Errorf("generate placeholder PNG: %w", err)
		}
		imageReplaced = true
	}

	includeV3 := strings.EqualFold(spec, "chara_card_v3")
	finalPNG, err := SplicePNGCard(basePNG, cardJSON, includeV3)
	if err != nil {
		return nil, fmt.Errorf("splice PNG character card: %w", err)
	}

	if err := WriteFileAtomic(targetPath, finalPNG, 0o644); err != nil {
		return nil, fmt.Errorf("write character card %q: %w", avatar, err)
	}

	s.invalidateCache(avatar)
	if imageReplaced {
		thumbPath := filepath.Join(s.dirs.Thumbnails, "avatar", avatar)
		if IsPathUnderParent(s.dirs.Thumbnails, thumbPath) {
			_ = os.Remove(thumbPath)
		}
	}

	info, err := os.Stat(targetPath)
	if err != nil {
		return nil, err
	}
	return s.loadCachedOrDisk(avatar, targetPath, info)
}

// ImportPNG validates and imports a PNG character card or standalone JSON character card (max 16MB).
func (s *CharacterStore) ImportPNG(filename string, pngBytes []byte) (*CharacterCard, error) {
	if len(pngBytes) == 0 {
		return nil, errors.New("empty character card payload")
	}
	if len(pngBytes) > maxImportCardBytes {
		return nil, fmt.Errorf("character card exceeds maximum size of %d bytes", maxImportCardBytes)
	}

	trimmed := bytes.TrimSpace(pngBytes)
	isPNG := len(pngBytes) >= 8 && bytes.Equal(pngBytes[:8], pngSignature)
	isJSON := strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".json") ||
		(len(trimmed) > 0 && trimmed[0] == '{')

	var cardJSON []byte
	var finalPNG []byte
	var err error

	if isPNG {
		cardJSON, err = ParsePNGCard(pngBytes)
		if err != nil {
			return nil, fmt.Errorf("parse imported PNG card: %w", err)
		}
		finalPNG = pngBytes
	} else if isJSON {
		var check map[string]any
		if err := json.Unmarshal(trimmed, &check); err != nil || check == nil {
			return nil, fmt.Errorf("invalid character JSON: %w", err)
		}
		cardJSON = trimmed
		placeholder, err := generatePlaceholderPNG(256, 256)
		if err != nil {
			return nil, fmt.Errorf("generate placeholder PNG: %w", err)
		}
		specStr, _ := check["spec"].(string)
		finalPNG, err = SplicePNGCard(placeholder, cardJSON, strings.EqualFold(specStr, "chara_card_v3"))
		if err != nil {
			return nil, fmt.Errorf("splice JSON card into PNG: %w", err)
		}
	} else {
		return nil, errors.New("invalid PNG signature")
	}

	parsed, err := parseCharacterJSON("import.png", cardJSON)
	if err != nil {
		return nil, fmt.Errorf("decode character card JSON: %w", err)
	}

	stem := strings.TrimSpace(filepath.Base(filename))
	ext := filepath.Ext(stem)
	if strings.EqualFold(ext, ".png") || strings.EqualFold(ext, ".json") {
		stem = stem[:len(stem)-len(ext)]
	}
	if stem == "" || stem == "." || stem == ".." {
		stem = parsed.Name
	}
	stem = SanitizeFilename(stem)

	avatar, targetPath, err := s.pickUniqueAvatarPath(stem)
	if err != nil {
		return nil, err
	}

	if err := WriteFileAtomic(targetPath, finalPNG, 0o644); err != nil {
		return nil, fmt.Errorf("write imported character card %q: %w", avatar, err)
	}

	s.invalidateCache(avatar)
	info, err := os.Stat(targetPath)
	if err != nil {
		return nil, err
	}
	return s.loadCachedOrDisk(avatar, targetPath, info)
}

// Delete removes a character PNG card, its cached thumbnail, and optionally its chat folder.
func (s *CharacterStore) Delete(avatar string, deleteChats bool) error {
	charPath, err := s.AvatarPath(avatar)
	if err != nil {
		return err
	}
	baseName := filepath.Base(charPath)

	if err := os.Remove(charPath); err != nil {
		return err
	}
	s.invalidateCache(baseName)

	thumbPath := filepath.Join(s.dirs.Thumbnails, "avatar", baseName)
	if IsPathUnderParent(s.dirs.Thumbnails, thumbPath) && thumbPath != s.dirs.Thumbnails {
		_ = os.Remove(thumbPath)
	}

	if deleteChats {
		stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
		cleanStem := SanitizeFilename(stem)
		chatDir := filepath.Join(s.dirs.Chats, cleanStem)
		if IsPathUnderParent(s.dirs.Chats, chatDir) && chatDir != s.dirs.Chats {
			if err := os.RemoveAll(chatDir); err != nil {
				return fmt.Errorf("delete character chats: %w", err)
			}
		}
	}

	return nil
}

// AvatarPath validates and resolves an avatar filename strictly inside dirs.Characters.
func (s *CharacterStore) AvatarPath(avatar string) (string, error) {
	trimmed := strings.TrimSpace(avatar)
	if trimmed == "" {
		return "", errors.New("avatar filename is empty")
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("invalid avatar filename: %q", avatar)
	}

	candidate := filepath.Join(s.dirs.Characters, trimmed)
	if !IsPathUnderParent(s.dirs.Characters, candidate) || candidate == s.dirs.Characters {
		return "", fmt.Errorf("avatar path escapes characters directory: %q", avatar)
	}

	if filepath.Ext(trimmed) == "" {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			withExt := filepath.Join(s.dirs.Characters, trimmed+".png")
			if IsPathUnderParent(s.dirs.Characters, withExt) {
				if _, err2 := os.Stat(withExt); err2 == nil {
					return withExt, nil
				}
			}
		}
	}
	return candidate, nil
}

// ThumbnailPath returns a cached max-240x360 PNG thumbnail under dirs.Thumbnails/avatar/<avatar>,
// resizing with CatmullRom only when missing or older than the source avatar, deduplicated per avatar.
func (s *CharacterStore) ThumbnailPath(avatar string) (string, error) {
	srcPath, err := s.AvatarPath(avatar)
	if err != nil {
		return "", err
	}
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return "", err
	}

	baseName := filepath.Base(srcPath)
	thumbPath := filepath.Join(s.dirs.Thumbnails, "avatar", baseName)
	if !IsPathUnderParent(s.dirs.Thumbnails, thumbPath) || thumbPath == s.dirs.Thumbnails {
		return "", fmt.Errorf("thumbnail path escapes thumbnails directory: %q", avatar)
	}

	mu := s.thumbLock(baseName)
	mu.Lock()
	defer mu.Unlock()

	if thumbInfo, err := os.Stat(thumbPath); err == nil && thumbInfo.Size() > 0 && !srcInfo.ModTime().After(thumbInfo.ModTime()) {
		return thumbPath, nil
	}

	f, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	srcImg, _, err := image.Decode(f)
	_ = f.Close()
	if err != nil {
		return "", fmt.Errorf("decode avatar %q: %w", baseName, err)
	}

	srcBounds := srcImg.Bounds()
	srcW, srcH := srcBounds.Dx(), srcBounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return "", fmt.Errorf("invalid avatar dimensions for %q", baseName)
	}

	dstW, dstH := srcW, srcH
	if srcW > maxThumbWidth || srcH > maxThumbHeight {
		scale := math.Min(float64(maxThumbWidth)/float64(srcW), float64(maxThumbHeight)/float64(srcH))
		dstW = max(int(math.Round(float64(srcW)*scale)), 1)
		dstH = max(int(math.Round(float64(srcH)*scale)), 1)
	}

	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), srcImg, srcBounds, xdraw.Over, nil)

	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&buf, dst); err != nil {
		return "", fmt.Errorf("encode thumbnail %q: %w", baseName, err)
	}
	if err := WriteFileAtomic(thumbPath, buf.Bytes(), 0o644); err != nil {
		return "", fmt.Errorf("write thumbnail %q: %w", baseName, err)
	}

	return thumbPath, nil
}

func (s *CharacterStore) thumbLock(name string) *sync.Mutex {
	s.thumbLocksMu.Lock()
	defer s.thumbLocksMu.Unlock()
	mu, ok := s.thumbLocks[name]
	if !ok {
		mu = &sync.Mutex{}
		s.thumbLocks[name] = mu
	}
	return mu
}

func (s *CharacterStore) invalidateCache(avatar string) {
	s.cacheMu.Lock()
	delete(s.cache, avatar)
	s.cacheMu.Unlock()
}

func (s *CharacterStore) loadCachedOrDisk(avatar, fullPath string, info os.FileInfo) (*CharacterCard, error) {
	mtimeNano := info.ModTime().UnixNano()
	size := info.Size()

	s.cacheMu.RLock()
	if cached, ok := s.cache[avatar]; ok && cached.mtimeNano == mtimeNano && cached.size == size {
		card := cloneCharacterCard(cached.card)
		s.cacheMu.RUnlock()
		return card, nil
	}
	s.cacheMu.RUnlock()

	card, err := s.loadCharacterFromFile(avatar, fullPath, mtimeNano, size)
	if err != nil {
		return nil, err
	}

	s.cacheMu.Lock()
	s.cache[avatar] = cachedCharacter{
		mtimeNano: mtimeNano,
		size:      size,
		card:      card,
	}
	s.cacheMu.Unlock()

	return cloneCharacterCard(card), nil
}

func (s *CharacterStore) loadCharacterFromFile(avatar, fullPath string, mtimeNano, size int64) (*CharacterCard, error) {
	jsonBytes, err := ParsePNGCardFile(fullPath)
	if err != nil {
		return nil, err
	}
	card, err := parseCharacterJSON(avatar, jsonBytes)
	if err != nil {
		return nil, err
	}
	card.Avatar = avatar
	card.FileSize = size
	card.DateAdded = mtimeNano / int64(time.Millisecond)
	card.DateLastChat, card.ChatSize = s.statCharacterChats(avatar)
	return card, nil
}

func (s *CharacterStore) statCharacterChats(avatar string) (int64, int64) {
	stem := strings.TrimSuffix(avatar, filepath.Ext(avatar))
	chatDir := filepath.Join(s.dirs.Chats, SanitizeFilename(stem))
	if !IsPathUnderParent(s.dirs.Chats, chatDir) || chatDir == s.dirs.Chats {
		return 0, 0
	}
	entries, err := os.ReadDir(chatDir)
	if err != nil {
		return 0, 0
	}
	var lastChat int64
	var totalSize int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		totalSize += info.Size()
		if modMs := info.ModTime().UnixMilli(); modMs > lastChat {
			lastChat = modMs
		}
	}
	return lastChat, totalSize
}

func (s *CharacterStore) resolveSaveAvatarPath(card *CharacterCard) (string, string, error) {
	rawAvatar := strings.TrimSpace(card.Avatar)
	if rawAvatar != "" {
		if strings.ContainsAny(rawAvatar, "/\\") || rawAvatar == "." || rawAvatar == ".." {
			return "", "", fmt.Errorf("invalid avatar filename: %q", card.Avatar)
		}
		stem := rawAvatar
		if strings.HasSuffix(strings.ToLower(stem), ".png") {
			stem = stem[:len(stem)-len(".png")]
		}
		avatar := SanitizeFilename(stem) + ".png"
		fullPath := filepath.Join(s.dirs.Characters, avatar)
		if !IsPathUnderParent(s.dirs.Characters, fullPath) || fullPath == s.dirs.Characters {
			return "", "", fmt.Errorf("avatar path escapes characters directory: %q", card.Avatar)
		}
		return avatar, fullPath, nil
	}

	stem := SanitizeFilename(card.Name)
	if stem == "" || stem == "untitled" {
		if strings.TrimSpace(card.Name) == "" {
			stem = "Character_" + RandomHex(4)
		}
	}
	avatar := stem + ".png"
	fullPath := filepath.Join(s.dirs.Characters, avatar)
	if !IsPathUnderParent(s.dirs.Characters, fullPath) || fullPath == s.dirs.Characters {
		return "", "", fmt.Errorf("avatar path escapes characters directory: %q", avatar)
	}
	return avatar, fullPath, nil
}

func (s *CharacterStore) pickUniqueAvatarPath(stem string) (string, string, error) {
	base := SanitizeFilename(stem)
	for i := 0; i < 1000; i++ {
		var avatar string
		if i == 0 {
			avatar = base + ".png"
		} else {
			avatar = fmt.Sprintf("%s_%d.png", base, i)
		}
		fullPath := filepath.Join(s.dirs.Characters, avatar)
		if !IsPathUnderParent(s.dirs.Characters, fullPath) || fullPath == s.dirs.Characters {
			return "", "", fmt.Errorf("avatar path escapes characters directory: %q", avatar)
		}
		if _, err := os.Stat(fullPath); os.IsNotExist(err) {
			return avatar, fullPath, nil
		}
	}
	avatar := fmt.Sprintf("%s_%s.png", base, RandomHex(4))
	fullPath := filepath.Join(s.dirs.Characters, avatar)
	if !IsPathUnderParent(s.dirs.Characters, fullPath) || fullPath == s.dirs.Characters {
		return "", "", fmt.Errorf("avatar path escapes characters directory: %q", avatar)
	}
	return avatar, fullPath, nil
}

func parseCharacterJSON(avatar string, jsonBytes []byte) (*CharacterCard, error) {
	var raw map[string]any
	if err := json.Unmarshal(jsonBytes, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("character card JSON must be an object")
	}

	dataMap, _ := raw["data"].(map[string]any)

	card := &CharacterCard{
		Avatar:             avatar,
		Name:               pickCardString(dataMap, raw, "name"),
		Description:        pickCardString(dataMap, raw, "description"),
		Personality:        pickCardString(dataMap, raw, "personality"),
		Scenario:           pickCardString(dataMap, raw, "scenario"),
		FirstMes:           pickCardString(dataMap, raw, "first_mes"),
		MesExample:         pickCardString(dataMap, raw, "mes_example"),
		CreatorNotes:       pickCardString(dataMap, raw, "creator_notes", "creatorcomment"),
		SystemPrompt:       pickCardString(dataMap, raw, "system_prompt"),
		PostHistoryInstr:   pickCardString(dataMap, raw, "post_history_instructions"),
		AlternateGreetings: pickCardStringSlice(dataMap, raw, "alternate_greetings"),
		Tags:               pickCardStringSlice(dataMap, raw, "tags"),
		Creator:            pickCardString(dataMap, raw, "creator"),
		CharacterVersion:   pickCardString(dataMap, raw, "character_version"),
		Spec:               pickCardString(raw, dataMap, "spec"),
		SpecVersion:        pickCardString(raw, dataMap, "spec_version"),
		CreateDate:         pickCardString(raw, dataMap, "create_date"),
		Chat:               pickCardString(raw, dataMap, "chat"),
		Raw:                raw,
	}

	if card.Name == "" {
		card.Name = strings.TrimSuffix(avatar, filepath.Ext(avatar))
	}

	if ext, ok := dataMap["extensions"].(map[string]any); ok && ext != nil {
		card.Extensions = deepCloneMap(ext)
	} else if ext, ok := raw["extensions"].(map[string]any); ok && ext != nil {
		card.Extensions = deepCloneMap(ext)
	}

	var rawBook any
	if dataMap != nil {
		rawBook = dataMap["character_book"]
	}
	if rawBook == nil {
		rawBook = raw["character_book"]
	}
	if rawBook != nil {
		if bookBytes, err := json.Marshal(rawBook); err == nil {
			if book, err := ParseWorldBookJSON(bookBytes, card.Name+" Lorebook"); err == nil {
				card.CharacterBook = book
			}
		}
	}

	return card, nil
}

func pickCardString(primary, fallback map[string]any, keys ...string) string {
	for _, k := range keys {
		if primary != nil {
			if s, ok := primary[k].(string); ok && s != "" {
				return s
			}
		}
		if fallback != nil {
			if s, ok := fallback[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func pickCardStringSlice(primary, fallback map[string]any, key string) []string {
	if primary != nil {
		if v, ok := primary[key]; ok {
			if sl := anyToStringSlice(v); len(sl) > 0 {
				return sl
			}
		}
	}
	if fallback != nil {
		if v, ok := fallback[key]; ok {
			if sl := anyToStringSlice(v); len(sl) > 0 {
				return sl
			}
		}
	}
	return nil
}

func cloneCharacterCard(src *CharacterCard) *CharacterCard {
	if src == nil {
		return nil
	}
	cp := *src
	if src.AlternateGreetings != nil {
		cp.AlternateGreetings = append([]string(nil), src.AlternateGreetings...)
	}
	if src.Tags != nil {
		cp.Tags = append([]string(nil), src.Tags...)
	}
	if src.Extensions != nil {
		cp.Extensions = deepCloneMap(src.Extensions)
	}
	return &cp
}

// generatePlaceholderPNG synthesizes a crisp obsidian gradient PNG purely in Go without CGO.
func generatePlaceholderPNG(width, height int) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	cx := float64(width) * 0.5
	cy := float64(height) * 0.38
	maxDist := math.Hypot(cx, float64(height)-cy)

	for y := 0; y < height; y++ {
		ty := float64(y) / float64(height-1)
		for x := 0; x < width; x++ {
			// Vertical obsidian base gradient (#141521 -> #07070c)
			r := 20.0*(1.0-ty) + 7.0*ty
			g := 21.0*(1.0-ty) + 7.0*ty
			b := 33.0*(1.0-ty) + 12.0*ty

			// Subtle indigo-violet radial ambient highlight
			dist := math.Hypot(float64(x)-cx, float64(y)-cy) / maxDist
			glow := math.Max(0, 1.0-dist*1.35)
			glow = glow * glow
			r += 48.0 * glow
			g += 32.0 * glow
			b += 92.0 * glow

			// Subtle 1px slate inner border
			if x == 0 || y == 0 || x == width-1 || y == height-1 {
				r, g, b = 42, 44, 66
			}

			img.SetRGBA(x, y, color.RGBA{
				R: clampByte(r),
				G: clampByte(g),
				B: clampByte(b),
				A: 255,
			})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}
