package compat

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	chatMaxLineBytes       = 16 * 1024 * 1024
	chatTailHashWindow     = 4096
	chatBackupThrottle     = 60 * time.Second
	chatBackupMaxRetained  = 10
	chatPreviewMaxRunes    = 240
	chatSearchDefaultLimit = 50
)

// ErrIntegrityMismatch is returned by AppendMessages when the file size or trailing hash changed concurrently.
var ErrIntegrityMismatch = errors.New("chat file integrity mismatch")

// ChatHeader represents line 0 of a SillyTavern JSONL chat file.
type ChatHeader struct {
	UserName      string         `json:"user_name"`
	CharacterName string         `json:"character_name"`
	CreateDate    string         `json:"create_date,omitempty"`
	ChatMetadata  map[string]any `json:"chat_metadata,omitempty"`
}

// UnmarshalJSON tolerates both string and numeric create_date values from legacy SillyTavern chats.
func (h *ChatHeader) UnmarshalJSON(data []byte) error {
	type alias ChatHeader
	aux := struct {
		CreateDate json.RawMessage `json:"create_date"`
		*alias
	}{
		alias: (*alias)(h),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	h.CreateDate = rawJSONToString(aux.CreateDate)
	return nil
}

// ChatMessage represents a single message line (lines 1..N) in a SillyTavern JSONL chat file.
type ChatMessage struct {
	Name        string         `json:"name"`
	IsUser      bool           `json:"is_user"`
	IsSystem    bool           `json:"is_system,omitempty"`
	SendDate    string         `json:"send_date,omitempty"`
	Mes         string         `json:"mes"`
	SwipeID     int            `json:"swipe_id,omitempty"`
	Swipes      []string       `json:"swipes,omitempty"`
	SwipeInfo   []any          `json:"swipe_info,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
	ForceAvatar string         `json:"force_avatar,omitempty"`
	GenStarted  string         `json:"gen_started,omitempty"`
	GenFinished string         `json:"gen_finished,omitempty"`
	Title       string         `json:"title,omitempty"`
}

// UnmarshalJSON tolerates both string and numeric send_date values from legacy SillyTavern chats.
func (m *ChatMessage) UnmarshalJSON(data []byte) error {
	type alias ChatMessage
	aux := struct {
		SendDate json.RawMessage `json:"send_date"`
		*alias
	}{
		alias: (*alias)(m),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	m.SendDate = rawJSONToString(aux.SendDate)
	return nil
}

// ChatFileInfo describes a chat file in a character's chat folder for fast listing.
type ChatFileInfo struct {
	FileName     string `json:"file_name"`
	FileID       string `json:"file_id"`
	FileSize     int64  `json:"file_size"`
	ModTime      int64  `json:"mod_time"`
	MessageCount int    `json:"chat_items"`
	LastMessage  string `json:"mes"`
	LastMesDate  string `json:"last_mes"`
}

// ChatLoadResult contains a parsed JSONL chat together with its optimistic-concurrency integrity token.
type ChatLoadResult struct {
	FileName string        `json:"file_name"`
	FileSize int64         `json:"file_size"`
	TailHash string        `json:"tail_hash"`
	Header   ChatHeader    `json:"header"`
	Messages []ChatMessage `json:"messages"`
}

// ChatSearchHit represents a matching message discovered by SearchChats.
type ChatSearchHit struct {
	Character    string `json:"character"`
	FileName     string `json:"file_name"`
	MessageIndex int    `json:"message_index"`
	Sender       string `json:"sender"`
	IsUser       bool   `json:"is_user"`
	SendDate     string `json:"send_date,omitempty"`
	Snippet      string `json:"snippet"`
}

// ChatStore manages SillyTavern-compatible JSONL chats with per-file write serialization and O(1) appends.
type ChatStore struct {
	dirs *UserDirectories

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex

	backupMu   sync.Mutex
	lastBackup map[string]time.Time
}

// NewChatStore creates a ChatStore backed by dirs.Chats and dirs.Backups.
func NewChatStore(dirs *UserDirectories) *ChatStore {
	return &ChatStore{
		dirs:       dirs,
		locks:      make(map[string]*sync.Mutex),
		lastBackup: make(map[string]time.Time),
	}
}

// ChatDirForCharacter maps a character avatar ("Seraphina.png") or name ("Seraphina")
// to its sanitized chat directory strictly contained under dirs.Chats.
func (s *ChatStore) ChatDirForCharacter(avatarOrName string) (string, error) {
	trimmed := strings.TrimSpace(avatarOrName)
	if trimmed == "" {
		return "", errors.New("character name is empty")
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("invalid character name: %q", avatarOrName)
	}
	stem := trimmed
	if strings.HasSuffix(strings.ToLower(stem), ".png") {
		stem = stem[:len(stem)-len(".png")]
	}
	clean := SanitizeFilename(stem)
	dir := filepath.Join(s.dirs.Chats, clean)
	if !IsPathUnderParent(s.dirs.Chats, dir) || dir == s.dirs.Chats {
		return "", fmt.Errorf("chat directory escapes chats root: %q", avatarOrName)
	}
	return dir, nil
}

// ListChats concurrently scans all JSONL files for a character and returns metadata sorted newest first.
func (s *ChatStore) ListChats(avatarOrName string) ([]ChatFileInfo, error) {
	dir, err := s.ChatDirForCharacter(avatarOrName)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []ChatFileInfo{}, nil
		}
		return nil, err
	}

	type scanJob struct {
		name string
		path string
		info os.FileInfo
	}
	jobs := make([]scanJob, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(dir, name)
		if !IsPathUnderParent(dir, fullPath) {
			continue
		}
		jobs = append(jobs, scanJob{name: name, path: fullPath, info: info})
	}

	if len(jobs) == 0 {
		return []ChatFileInfo{}, nil
	}

	results := make([]ChatFileInfo, len(jobs))
	workers := runtime.NumCPU() * 2
	if workers > 16 {
		workers = 16
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	if workers < 1 {
		workers = 1
	}

	idxCh := make(chan int, len(jobs))
	for i := range jobs {
		idxCh <- i
	}
	close(idxCh)

	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range idxCh {
				j := jobs[idx]
				results[idx] = scanChatFileSummary(j.name, j.path, j.info)
			}
		}()
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].ModTime != results[j].ModTime {
			return results[i].ModTime > results[j].ModTime
		}
		return results[i].FileName > results[j].FileName
	})

	return results, nil
}

// GetChat streams a JSONL chat file using a 16MB max line buffer and returns header, messages, and integrity token.
func (s *ChatStore) GetChat(avatarOrName, fileName string) (*ChatLoadResult, error) {
	fullPath, cleanName, err := s.chatFilePath(avatarOrName, fileName)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fileSize, tailHash, err := computeFileSizeAndTailHashFromFile(f)
	if err != nil {
		return nil, err
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), chatMaxLineBytes)

	var header ChatHeader
	headerParsed := false
	messages := make([]ChatMessage, 0)
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if !headerParsed {
			if err := json.Unmarshal(line, &header); err != nil {
				return nil, fmt.Errorf("parse chat header at line %d: %w", lineNum, err)
			}
			headerParsed = true
			continue
		}
		var msg ChatMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			return nil, fmt.Errorf("parse chat message at line %d: %w", lineNum, err)
		}
		messages = append(messages, msg)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan chat %q: %w", cleanName, err)
	}

	return &ChatLoadResult{
		FileName: cleanName,
		FileSize: fileSize,
		TailHash: tailHash,
		Header:   header,
		Messages: messages,
	}, nil
}

// CreateChat creates a new timestamped JSONL chat file with a SillyTavern header and optional greeting message.
func (s *ChatStore) CreateChat(avatarOrName, userName, charName, firstMes string, alternateGreetings []string) (*ChatLoadResult, error) {
	dir, err := s.ChatDirForCharacter(avatarOrName)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create chat directory: %w", err)
	}

	if strings.TrimSpace(userName) == "" {
		userName = "User"
	}
	if strings.TrimSpace(charName) == "" {
		charName = strings.TrimSuffix(strings.TrimSpace(avatarOrName), filepath.Ext(strings.TrimSpace(avatarOrName)))
	}

	now := time.Now()
	stamp := HumanizedDateTime(now)
	base := fmt.Sprintf("%s - %s", SanitizeFilename(charName), stamp)
	fileName := base + ".jsonl"
	if _, err := os.Stat(filepath.Join(dir, fileName)); err == nil {
		fileName = fmt.Sprintf("%s_%s.jsonl", base, RandomHex(2))
	}

	header := ChatHeader{
		UserName:      userName,
		CharacterName: charName,
		CreateDate:    stamp,
		ChatMetadata:  map[string]any{},
	}

	messages := make([]ChatMessage, 0, 1)
	if firstMes != "" || len(alternateGreetings) > 0 {
		var swipes []string
		if len(alternateGreetings) > 0 {
			swipes = make([]string, 0, 1+len(alternateGreetings))
			swipes = append(swipes, firstMes)
			swipes = append(swipes, alternateGreetings...)
		}
		messages = append(messages, ChatMessage{
			Name:     charName,
			IsUser:   false,
			IsSystem: false,
			SendDate: now.UTC().Format(time.RFC3339),
			Mes:      firstMes,
			SwipeID:  0,
			Swipes:   swipes,
			Extra:    map[string]any{},
		})
	}

	fileSize, tailHash, err := s.SaveChat(avatarOrName, fileName, header, messages)
	if err != nil {
		return nil, err
	}

	return &ChatLoadResult{
		FileName: fileName,
		FileSize: fileSize,
		TailHash: tailHash,
		Header:   header,
		Messages: messages,
	}, nil
}

// SaveChat atomically rewrites a JSONL chat file under a per-file mutex and writes a throttled backup.
func (s *ChatStore) SaveChat(avatarOrName, fileName string, header ChatHeader, messages []ChatMessage) (int64, string, error) {
	fullPath, cleanName, err := s.chatFilePath(avatarOrName, fileName)
	if err != nil {
		return 0, "", err
	}

	mu := s.fileLock(fullPath)
	mu.Lock()
	defer mu.Unlock()

	var buf bytes.Buffer
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return 0, "", fmt.Errorf("marshal chat header: %w", err)
	}
	buf.Write(headerBytes)
	buf.WriteByte('\n')

	for i, msg := range messages {
		msgBytes, err := json.Marshal(msg)
		if err != nil {
			return 0, "", fmt.Errorf("marshal chat message %d: %w", i, err)
		}
		buf.Write(msgBytes)
		buf.WriteByte('\n')
	}

	data := buf.Bytes()
	if err := WriteFileAtomic(fullPath, data, 0o644); err != nil {
		return 0, "", fmt.Errorf("write chat %q: %w", cleanName, err)
	}

	s.maybeWriteBackup(filepath.Base(filepath.Dir(fullPath)), cleanName, data)

	return int64(len(data)), tailHashFromBytes(data), nil
}

// AppendMessages performs an O(1) locked append of new JSONL message lines with optimistic integrity verification.
func (s *ChatStore) AppendMessages(avatarOrName, fileName string, expectedSize int64, expectedTailHash string, newMessages []ChatMessage) (int64, string, error) {
	fullPath, cleanName, err := s.chatFilePath(avatarOrName, fileName)
	if err != nil {
		return 0, "", err
	}

	mu := s.fileLock(fullPath)
	mu.Lock()
	defer mu.Unlock()

	curSize, curHash, lastByte, err := inspectChatFileTail(fullPath)
	if err != nil {
		return 0, "", err
	}

	if expectedSize >= 0 {
		if curSize != expectedSize {
			return 0, "", ErrIntegrityMismatch
		}
		if expectedTailHash != "" && curHash != expectedTailHash {
			return 0, "", ErrIntegrityMismatch
		}
	}

	if len(newMessages) == 0 {
		return curSize, curHash, nil
	}

	var buf bytes.Buffer
	if curSize > 0 && lastByte != '\n' {
		buf.WriteByte('\n')
	}
	for i, msg := range newMessages {
		msgBytes, err := json.Marshal(msg)
		if err != nil {
			return 0, "", fmt.Errorf("marshal appended message %d: %w", i, err)
		}
		buf.Write(msgBytes)
		buf.WriteByte('\n')
	}

	f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, "", fmt.Errorf("open chat %q for append: %w", cleanName, err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		return 0, "", fmt.Errorf("append to chat %q: %w", cleanName, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, "", fmt.Errorf("sync appended chat %q: %w", cleanName, err)
	}
	if err := f.Close(); err != nil {
		return 0, "", err
	}

	newSize, newHash, err := computeFileSizeAndTailHash(fullPath)
	if err != nil {
		return 0, "", err
	}
	return newSize, newHash, nil
}

// DeleteChat removes a single JSONL chat file for a character.
func (s *ChatStore) DeleteChat(avatarOrName, fileName string) error {
	fullPath, _, err := s.chatFilePath(avatarOrName, fileName)
	if err != nil {
		return err
	}

	mu := s.fileLock(fullPath)
	mu.Lock()
	defer mu.Unlock()

	return os.Remove(fullPath)
}

// RenameChat renames a chat file within the character's chat folder and returns the normalized new filename.
func (s *ChatStore) RenameChat(avatarOrName, oldName, newName string) (string, error) {
	oldPath, _, err := s.chatFilePath(avatarOrName, oldName)
	if err != nil {
		return "", err
	}

	trimmedNew := strings.TrimSpace(newName)
	if trimmedNew == "" {
		return "", errors.New("new chat filename is empty")
	}
	if strings.ContainsAny(trimmedNew, "/\\") || trimmedNew == "." || trimmedNew == ".." {
		return "", fmt.Errorf("invalid new chat filename: %q", newName)
	}
	newStem := trimmedNew
	if strings.HasSuffix(strings.ToLower(newStem), ".jsonl") {
		newStem = newStem[:len(newStem)-len(".jsonl")]
	}
	sanitizedNew := SanitizeFilename(newStem) + ".jsonl"

	newPath, cleanNewName, err := s.chatFilePath(avatarOrName, sanitizedNew)
	if err != nil {
		return "", err
	}
	if oldPath == newPath {
		return cleanNewName, nil
	}

	// Lock both paths in deterministic order to avoid deadlocks.
	first, second := oldPath, newPath
	if first > second {
		first, second = second, first
	}
	mu1 := s.fileLock(first)
	mu2 := s.fileLock(second)
	mu1.Lock()
	defer mu1.Unlock()
	mu2.Lock()
	defer mu2.Unlock()

	if _, err := os.Stat(oldPath); err != nil {
		return "", err
	}
	if _, err := os.Stat(newPath); err == nil {
		return "", fmt.Errorf("target chat file already exists: %q", cleanNewName)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return "", err
	}
	return cleanNewName, nil
}

// SearchChats performs a case-insensitive substring search over chat messages.
// When avatarOrName is empty, all character chat directories under dirs.Chats are searched.
func (s *ChatStore) SearchChats(avatarOrName, query string, limit int) ([]ChatSearchHit, error) {
	trimmedQuery := strings.TrimSpace(query)
	if trimmedQuery == "" {
		return []ChatSearchHit{}, nil
	}
	if limit <= 0 {
		limit = chatSearchDefaultLimit
	}
	queryLower := strings.ToLower(trimmedQuery)

	type charDirEntry struct {
		character string
		dirPath   string
	}
	dirsToSearch := make([]charDirEntry, 0)

	if strings.TrimSpace(avatarOrName) != "" {
		dir, err := s.ChatDirForCharacter(avatarOrName)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirsToSearch = append(dirsToSearch, charDirEntry{
				character: filepath.Base(dir),
				dirPath:   dir,
			})
		}
	} else {
		topEntries, err := os.ReadDir(s.dirs.Chats)
		if err != nil {
			if os.IsNotExist(err) {
				return []ChatSearchHit{}, nil
			}
			return nil, err
		}
		for _, e := range topEntries {
			if !e.IsDir() {
				continue
			}
			subDir := filepath.Join(s.dirs.Chats, e.Name())
			if !IsPathUnderParent(s.dirs.Chats, subDir) {
				continue
			}
			dirsToSearch = append(dirsToSearch, charDirEntry{
				character: e.Name(),
				dirPath:   subDir,
			})
		}
	}

	type candidateFile struct {
		character string
		fileName  string
		fullPath  string
		modTime   int64
	}
	files := make([]candidateFile, 0)
	for _, cd := range dirsToSearch {
		entries, err := os.ReadDir(cd.dirPath)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".jsonl") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			fullPath := filepath.Join(cd.dirPath, e.Name())
			if !IsPathUnderParent(cd.dirPath, fullPath) {
				continue
			}
			files = append(files, candidateFile{
				character: cd.character,
				fileName:  e.Name(),
				fullPath:  fullPath,
				modTime:   info.ModTime().UnixMilli(),
			})
		}
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime > files[j].modTime
	})

	hits := make([]ChatSearchHit, 0)
	for _, cf := range files {
		if len(hits) >= limit {
			break
		}
		f, err := os.Open(cf.fullPath)
		if err != nil {
			continue
		}

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), chatMaxLineBytes)
		seenHeader := false
		msgIndex := 0

		for scanner.Scan() {
			rawLine := bytes.TrimSpace(scanner.Bytes())
			if len(rawLine) == 0 {
				continue
			}
			if !seenHeader {
				seenHeader = true
				continue
			}

			// Fast case-insensitive pre-check before JSON decoding.
			if strings.Contains(strings.ToLower(string(rawLine)), queryLower) {
				var msg ChatMessage
				if err := json.Unmarshal(rawLine, &msg); err == nil {
					if snippet, ok := buildSearchSnippet(msg.Mes, queryLower); ok {
						hits = append(hits, ChatSearchHit{
							Character:    cf.character,
							FileName:     cf.fileName,
							MessageIndex: msgIndex,
							Sender:       msg.Name,
							IsUser:       msg.IsUser,
							SendDate:     msg.SendDate,
							Snippet:      snippet,
						})
						if len(hits) >= limit {
							break
						}
					}
				}
			}
			msgIndex++
		}
		_ = f.Close()
	}

	return hits, nil
}

func (s *ChatStore) fileLock(fullPath string) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	mu, ok := s.locks[fullPath]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[fullPath] = mu
	}
	return mu
}

func (s *ChatStore) chatFilePath(avatarOrName, fileName string) (string, string, error) {
	dir, err := s.ChatDirForCharacter(avatarOrName)
	if err != nil {
		return "", "", err
	}
	trimmed := strings.TrimSpace(fileName)
	if trimmed == "" {
		return "", "", errors.New("chat filename is empty")
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", "", fmt.Errorf("invalid chat filename: %q", fileName)
	}
	if !strings.HasSuffix(strings.ToLower(trimmed), ".jsonl") {
		trimmed += ".jsonl"
	}
	fullPath := filepath.Join(dir, trimmed)
	if !IsPathUnderParent(dir, fullPath) || fullPath == dir {
		return "", "", fmt.Errorf("chat file path escapes character chat directory: %q", fileName)
	}
	return fullPath, trimmed, nil
}

func (s *ChatStore) maybeWriteBackup(charDirName, chatFileName string, data []byte) {
	chatStem := strings.TrimSuffix(chatFileName, filepath.Ext(chatFileName))
	prefix := fmt.Sprintf("chat_%s_%s_", SanitizeFilename(charDirName), SanitizeFilename(chatStem))

	now := time.Now()
	s.backupMu.Lock()
	if last, ok := s.lastBackup[prefix]; ok && now.Sub(last) < chatBackupThrottle {
		s.backupMu.Unlock()
		return
	}
	s.lastBackup[prefix] = now
	s.backupMu.Unlock()

	backupName := fmt.Sprintf("%s%s.jsonl", prefix, now.UTC().Format("20060102-150405.000000000"))
	backupPath := filepath.Join(s.dirs.Backups, backupName)
	if !IsPathUnderParent(s.dirs.Backups, backupPath) || backupPath == s.dirs.Backups {
		return
	}
	if err := WriteFileAtomic(backupPath, data, 0o644); err != nil {
		return
	}

	entries, err := os.ReadDir(s.dirs.Backups)
	if err != nil {
		return
	}
	matched := make([]string, 0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(strings.ToLower(name), ".jsonl") {
			matched = append(matched, name)
		}
	}
	if len(matched) <= chatBackupMaxRetained {
		return
	}
	sort.Slice(matched, func(i, j int) bool {
		return matched[i] > matched[j]
	})
	for _, oldBackup := range matched[chatBackupMaxRetained:] {
		p := filepath.Join(s.dirs.Backups, oldBackup)
		if IsPathUnderParent(s.dirs.Backups, p) && p != s.dirs.Backups {
			_ = os.Remove(p)
		}
	}
}

func scanChatFileSummary(fileName, fullPath string, info os.FileInfo) ChatFileInfo {
	summary := ChatFileInfo{
		FileName:    fileName,
		FileID:      strings.TrimSuffix(fileName, filepath.Ext(fileName)),
		FileSize:    info.Size(),
		ModTime:     info.ModTime().UnixMilli(),
		LastMesDate: info.ModTime().UTC().Format(time.RFC3339),
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return summary
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 128*1024)
	nonEmptyCount := 0
	var lastLine []byte

	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			nonEmptyCount++
			lastLine = trimmed
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			break
		}
	}

	if nonEmptyCount > 1 {
		summary.MessageCount = nonEmptyCount - 1
		var msg ChatMessage
		if err := json.Unmarshal(lastLine, &msg); err == nil {
			summary.LastMessage = truncateRunes(msg.Mes, chatPreviewMaxRunes)
			if msg.SendDate != "" {
				summary.LastMesDate = msg.SendDate
			}
		}
	}
	return summary
}

func inspectChatFileTail(fullPath string) (int64, string, byte, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return 0, "", 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, "", 0, err
	}
	size := info.Size()
	if size == 0 {
		sum := sha256.Sum256(nil)
		return 0, hex.EncodeToString(sum[:]), 0, nil
	}

	start := size - chatTailHashWindow
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, "", 0, err
	}
	buf = buf[:n]
	sum := sha256.Sum256(buf)
	var lastByte byte
	if len(buf) > 0 {
		lastByte = buf[len(buf)-1]
	}
	return size, hex.EncodeToString(sum[:]), lastByte, nil
}

func computeFileSizeAndTailHash(fullPath string) (int64, string, error) {
	size, hash, _, err := inspectChatFileTail(fullPath)
	return size, hash, err
}

func computeFileSizeAndTailHashFromFile(f *os.File) (int64, string, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	size := info.Size()
	if size == 0 {
		sum := sha256.Sum256(nil)
		return 0, hex.EncodeToString(sum[:]), nil
	}
	start := size - chatTailHashWindow
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, "", err
	}
	sum := sha256.Sum256(buf[:n])
	return size, hex.EncodeToString(sum[:]), nil
}

func tailHashFromBytes(data []byte) string {
	tail := data
	if len(tail) > chatTailHashWindow {
		tail = tail[len(tail)-chatTailHashWindow:]
	}
	sum := sha256.Sum256(tail)
	return hex.EncodeToString(sum[:])
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func buildSearchSnippet(text, queryLower string) (string, bool) {
	lowerText := strings.ToLower(text)
	byteIdx := strings.Index(lowerText, queryLower)
	if byteIdx < 0 {
		return "", false
	}

	textRunes := []rune(text)
	matchRuneStart := len([]rune(lowerText[:byteIdx]))
	matchRuneLen := len([]rune(queryLower))

	start := matchRuneStart - 60
	if start < 0 {
		start = 0
	}
	end := matchRuneStart + matchRuneLen + 120
	if end > len(textRunes) {
		end = len(textRunes)
	}

	var b strings.Builder
	if start > 0 {
		b.WriteString("...")
	}
	b.WriteString(string(textRunes[start:end]))
	if end < len(textRunes) {
		b.WriteString("...")
	}
	return b.String(), true
}

func rawJSONToString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		return s
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&n); err == nil {
		return n.String()
	}
	return string(trimmed)
}

// UpdateMetadata replaces only the header metadata under the same lock as AppendMessages.
func (s *ChatStore) UpdateMetadata(character, file string, metadata map[string]json.RawMessage) (int64, string, error) {
	full, _, err := s.chatFilePath(character, file)
	if err != nil {
		return 0, "", err
	}
	lock := s.fileLock(full)
	lock.Lock()
	defer lock.Unlock()
	data, err := os.ReadFile(full)
	if err != nil {
		return 0, "", err
	}
	line, body, found := bytes.Cut(data, []byte("\n"))
	var header map[string]json.RawMessage
	if json.Unmarshal(line, &header) != nil || header == nil || header["mes"] != nil {
		return 0, "", errors.New("invalid chat header")
	}
	header["chat_metadata"], err = json.Marshal(metadata)
	if err != nil {
		return 0, "", err
	}
	out, err := json.Marshal(header)
	if err != nil {
		return 0, "", err
	}
	if found {
		if bytes.HasSuffix(line, []byte("\r")) {
			out = append(out, '\r')
		}
		out = append(out, '\n')
		out = append(out, body...)
	}
	if err := WriteFileAtomic(full, out, 0644); err != nil {
		return 0, "", err
	}
	return int64(len(out)), tailHashFromBytes(out), nil
}
