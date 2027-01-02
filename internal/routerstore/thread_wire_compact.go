package routerstore

import (
	"encoding/ascii85"
	"fmt"
)

// compactAlphabet avoids JSON escaping, including encoding/json's HTML escapes.
// The 86th character represents ascii85's zero-word abbreviation.
var compactAlphabet = func() []byte {
	out := make([]byte, 0, 86)
	for c := byte(33); c <= 126 && len(out) < 86; c++ {
		if c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			continue
		}
		out = append(out, c)
	}
	return out
}()
var compactReverse = func() [256]int16 {
	var table [256]int16
	for i := range table {
		table[i] = -1
	}
	for i, c := range compactAlphabet {
		table[c] = int16(i)
	}
	return table
}()

func encodeCompactPayload(raw []byte) string {
	encoded := make([]byte, ascii85.MaxEncodedLen(len(raw)))
	encoded = encoded[:ascii85.Encode(encoded, raw)]
	for i, c := range encoded {
		if c == 'z' {
			encoded[i] = compactAlphabet[85]
		} else {
			encoded[i] = compactAlphabet[int(c)-33]
		}
	}
	return string(encoded)
}

func decodeCompactPayload(encoded string) ([]byte, error) {
	// The service's request body is limited to 64 MiB. Keep the decoding
	// allocation bounded even when this helper is called outside the handler.
	if len(encoded) > 64<<20 {
		return nil, fmt.Errorf("%w: compact thread payload too large", ErrInvalidInput)
	}
	raw := make([]byte, len(encoded))
	// Count decoded bytes before allocation, accounting for the four-byte
	// zero-word abbreviation. Reject malformed groups and expansion bombs.
	decodedSize, digits := 0, 0
	for i := range encoded {
		n := compactReverse[encoded[i]]
		if n < 0 {
			return nil, fmt.Errorf("%w: invalid compact thread payload", ErrInvalidInput)
		}
		if n == 85 {
			if digits != 0 {
				return nil, fmt.Errorf("%w: misplaced compact zero word", ErrInvalidInput)
			}
			raw[i] = 'z'
			decodedSize += 4
		} else {
			raw[i] = byte(n) + 33
			digits++
			if digits == 5 {
				decodedSize += 4
				digits = 0
			}
		}
		if decodedSize > 48<<20 {
			return nil, fmt.Errorf("%w: decoded thread payload too large", ErrInvalidInput)
		}
	}
	if digits == 1 {
		return nil, fmt.Errorf("%w: incomplete compact group", ErrInvalidInput)
	}
	if digits > 1 {
		decodedSize += digits - 1
	}
	if decodedSize > 48<<20 {
		return nil, fmt.Errorf("%w: decoded thread payload too large", ErrInvalidInput)
	}
	decoded := make([]byte, decodedSize+3)
	n, consumed, err := ascii85.Decode(decoded, raw, true)
	if err != nil || consumed != len(raw) || n != decodedSize {
		return nil, fmt.Errorf("%w: malformed compact thread payload", ErrInvalidInput)
	}
	if encodeCompactPayload(decoded[:n]) != encoded {
		return nil, fmt.Errorf("%w: noncanonical compact thread payload", ErrInvalidInput)
	}
	return decoded[:n], nil
}

// V4 sends each identity field once and a JSON-safe ASCII85 payload. The
// expected digest remains inside the authenticated request, not in a header.
type ownedThreadWireV4 struct {
	ThreadID   string
	Agent      string
	Status     string
	LastSeenAt string
	Host       string
	Payload85  *string
	Expected   *ThreadSnapshot
}

func compactOwnedThread(r ThreadRecord) (ownedThreadWireV4, error) {
	if r.CreateOnly || (r.RetireWithReceipt && r.AcknowledgeReceipt) || (r.ResumeSuspended && (r.RetireWithReceipt || r.AcknowledgeReceipt)) || r.Agent == "" || r.Agent != r.UpdateOnlyAgent || r.Expected == nil || len(r.Expected.PayloadSHA256) != 32 {
		return ownedThreadWireV4{}, fmt.Errorf("%w: invalid compact thread update", ErrInvalidInput)
	}
	if r.Payload == nil {
		return ownedThreadWireV4{}, fmt.Errorf("%w: missing thread payload", ErrInvalidInput)
	}
	payload := encodeCompactPayload(r.Payload)
	return ownedThreadWireV4{ThreadID: r.ThreadID, Agent: r.Agent, Status: r.Status, LastSeenAt: r.LastSeenAt, Host: r.Host, Payload85: &payload, Expected: r.Expected}, nil
}
