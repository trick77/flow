package archivesearch

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"unicode/utf8"

	"github.com/trick77/flow/internal/redact"
)

// textBytes caps a text sent: a token is at least a byte, so it stays below the 8191 tokens the models take.
const textBytes = 8000

// textOf is a session as the model reads it.
func textOf(title, recap string) string {
	if recap != "" {
		title += "\n\n" + recap
	}
	return cut(redact.String(title))
}

// cut is s within textBytes, on a rune boundary.
func cut(s string) string {
	if len(s) <= textBytes {
		return s
	}
	n := textBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// hashOf is the text_hash of a text.
func hashOf(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// blob is v as stored.
func blob(v []float32) []byte {
	b := make([]byte, 0, 4*len(v))
	for _, f := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
	}
	return b
}

// dot is the dot product of query and the stored vector b, their cosine similarity since the models' vectors are of
// unit length. ok false: b has another length than query.
func dot(query []float32, b []byte) (sum float32, ok bool) {
	if len(b) != 4*len(query) {
		return 0, false
	}
	for i, q := range query {
		sum += q * math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return sum, true
}
