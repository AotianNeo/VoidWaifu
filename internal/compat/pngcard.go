package compat

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
)

var pngSignature = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// ErrNoCharacterData indicates a PNG image contains neither a ccv3 nor chara metadata chunk.
var ErrNoCharacterData = errors.New("no PNG character metadata chunk found")

// ParsePNGCardFile reads a PNG character card from disk and returns the decoded UTF-8 JSON payload.
// Prefers V3 ("ccv3") over V2/V1 ("chara"), matching SillyTavern's exact spec precedence.
func ParsePNGCardFile(filePath string) ([]byte, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	return ParsePNGCard(data)
}

// ParsePNGCard performs a zero-copy PNG chunk walk extracting base64-encoded "ccv3" or "chara" metadata
// from tEXt, iTXt, or zTXt chunks without decoding pixel data.
func ParsePNGCard(data []byte) ([]byte, error) {
	if len(data) < 8 || !bytes.Equal(data[:8], pngSignature) {
		return nil, errors.New("invalid PNG signature")
	}

	var charaRaw []byte
	var ccv3Raw []byte

	pos := 8
	for pos+12 <= len(data) {
		length := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		if length < 0 || pos+12+length > len(data) {
			break
		}
		chunkType := string(data[pos+4 : pos+8])
		payload := data[pos+8 : pos+8+length]
		pos += 12 + length

		switch chunkType {
		case "tEXt":
			if kw, val, ok := parseTextChunk(payload); ok {
				switch strings.ToLower(kw) {
				case "ccv3":
					ccv3Raw = val
				case "chara":
					charaRaw = val
				}
			}
		case "iTXt":
			if kw, val, ok := parseITXtChunk(payload); ok {
				switch strings.ToLower(kw) {
				case "ccv3":
					ccv3Raw = val
				case "chara":
					charaRaw = val
				}
			}
		case "zTXt":
			if kw, val, ok := parseZTXtChunk(payload); ok {
				switch strings.ToLower(kw) {
				case "ccv3":
					ccv3Raw = val
				case "chara":
					charaRaw = val
				}
			}
		case "IEND":
			goto done
		}
	}

done:
	selected := ccv3Raw
	if len(selected) == 0 {
		selected = charaRaw
	}
	if len(selected) == 0 {
		return nil, ErrNoCharacterData
	}

	decoded, err := decodeBase64Flexible(selected)
	if err != nil {
		return nil, fmt.Errorf("decode PNG character base64: %w", err)
	}
	return decoded, nil
}

// SplicePNGCard injects UTF-8 JSON character card metadata into a PNG byte slice without pixel re-encoding.
// Strips any pre-existing chara/ccv3 chunks and inserts fresh base64-encoded tEXt chunk(s) right before IEND.
func SplicePNGCard(pngData []byte, cardJSON []byte, includeV3 bool) ([]byte, error) {
	if len(pngData) < 8 || !bytes.Equal(pngData[:8], pngSignature) {
		return nil, errors.New("invalid PNG signature")
	}

	b64 := base64.StdEncoding.EncodeToString(cardJSON)
	var out bytes.Buffer
	out.Grow(len(pngData) + len(b64)*2 + 64)
	out.Write(pngSignature)

	inserted := false
	pos := 8
	for pos+12 <= len(pngData) {
		length := int(binary.BigEndian.Uint32(pngData[pos : pos+4]))
		if length < 0 || pos+12+length > len(pngData) {
			break
		}
		chunkStart := pos
		chunkEnd := pos + 12 + length
		chunkType := string(pngData[pos+4 : pos+8])
		payload := pngData[pos+8 : pos+8+length]
		pos = chunkEnd

		// Drop old chara / ccv3 metadata chunks
		if chunkType == "tEXt" || chunkType == "iTXt" || chunkType == "zTXt" {
			if nullIdx := bytes.IndexByte(payload, 0); nullIdx > 0 {
				kw := strings.ToLower(string(payload[:nullIdx]))
				if kw == "chara" || kw == "ccv3" {
					continue
				}
			}
		}

		if chunkType == "IEND" && !inserted {
			writePNGTextChunk(&out, "chara", b64)
			if includeV3 {
				writePNGTextChunk(&out, "ccv3", b64)
			}
			inserted = true
		}

		out.Write(pngData[chunkStart:chunkEnd])
		if chunkType == "IEND" {
			break
		}
	}

	if !inserted {
		writePNGTextChunk(&out, "chara", b64)
		if includeV3 {
			writePNGTextChunk(&out, "ccv3", b64)
		}
		writePNGChunk(&out, "IEND", nil)
	}

	return out.Bytes(), nil
}

func parseTextChunk(payload []byte) (string, []byte, bool) {
	idx := bytes.IndexByte(payload, 0)
	if idx <= 0 || idx+1 >= len(payload) {
		return "", nil, false
	}
	return string(payload[:idx]), payload[idx+1:], true
}

func parseZTXtChunk(payload []byte) (string, []byte, bool) {
	idx := bytes.IndexByte(payload, 0)
	if idx <= 0 || idx+2 >= len(payload) {
		return "", nil, false
	}
	kw := string(payload[:idx])
	// payload[idx+1] is compression method (0 = zlib)
	if payload[idx+1] != 0 {
		return "", nil, false
	}
	r, err := zlib.NewReader(bytes.NewReader(payload[idx+2:]))
	if err != nil {
		return "", nil, false
	}
	defer r.Close()
	val, err := io.ReadAll(r)
	if err != nil {
		return "", nil, false
	}
	return kw, val, true
}

func parseITXtChunk(payload []byte) (string, []byte, bool) {
	idx := bytes.IndexByte(payload, 0)
	if idx <= 0 || idx+3 >= len(payload) {
		return "", nil, false
	}
	kw := string(payload[:idx])
	compFlag := payload[idx+1]
	compMethod := payload[idx+2]
	rest := payload[idx+3:]

	// Skip language tag (null-terminated)
	langEnd := bytes.IndexByte(rest, 0)
	if langEnd < 0 || langEnd+1 >= len(rest) {
		return "", nil, false
	}
	rest = rest[langEnd+1:]

	// Skip translated keyword (null-terminated)
	transEnd := bytes.IndexByte(rest, 0)
	if transEnd < 0 || transEnd+1 >= len(rest) {
		return "", nil, false
	}
	textBytes := rest[transEnd+1:]
	if compFlag == 1 {
		if compMethod != 0 {
			return "", nil, false
		}
		r, err := zlib.NewReader(bytes.NewReader(textBytes))
		if err != nil {
			return "", nil, false
		}
		defer r.Close()
		out, err := io.ReadAll(r)
		if err != nil {
			return "", nil, false
		}
		return kw, out, true
	}
	return kw, textBytes, true
}

func decodeBase64Flexible(raw []byte) ([]byte, error) {
	cleaned := bytes.TrimSpace(raw)
	if decoded, err := base64.StdEncoding.DecodeString(string(cleaned)); err == nil {
		return decoded, nil
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(string(cleaned)); err == nil {
		return decoded, nil
	}
	return base64.URLEncoding.DecodeString(string(cleaned))
}

func writePNGTextChunk(out *bytes.Buffer, keyword, value string) {
	var payload bytes.Buffer
	payload.Grow(len(keyword) + 1 + len(value))
	payload.WriteString(keyword)
	payload.WriteByte(0)
	payload.WriteString(value)
	writePNGChunk(out, "tEXt", payload.Bytes())
}

func writePNGChunk(out *bytes.Buffer, chunkType string, payload []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(payload)))
	out.Write(lenBuf[:])

	typeBytes := []byte(chunkType)
	out.Write(typeBytes)
	if len(payload) > 0 {
		out.Write(payload)
	}

	crc := crc32.NewIEEE()
	_, _ = crc.Write(typeBytes)
	if len(payload) > 0 {
		_, _ = crc.Write(payload)
	}
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	out.Write(crcBuf[:])
}
