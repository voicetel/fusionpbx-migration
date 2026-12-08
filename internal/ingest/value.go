package ingest

import (
	"fmt"
	"time"
)

// valueToString converts one driver value to its snapshot string form.
// NULL is "". Byte slices are taken as text (FusionPBX stores nearly
// everything as text/uuid); pgx binary UUIDs ([16]byte) are formatted.
func valueToString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	case [16]byte: // pgx binary-format uuid.UUID
		return formatUUID(t)
	case time.Time:
		return t.Format(time.RFC3339Nano)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(t)
	}
}

// formatUUID renders the 16-byte binary form as 8-4-4-4-12 hex.
func formatUUID(b [16]byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 36)
	n := 0
	for i, c := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[n] = '-'
			n++
		}
		out[n] = hex[c>>4]
		out[n+1] = hex[c&0x0f]
		n += 2
	}
	return string(out)
}
