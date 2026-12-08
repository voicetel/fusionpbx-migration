package ingest

import (
	"sort"
	"strings"
)

// Policy decides which tables and columns a snapshot captures. A FusionPBX
// database holds far more than call-handling configuration: call detail
// records, voicemail and fax audio, e-mail queues, portal accounts with
// password hashes and API keys. None of it is needed to migrate routing,
// all of it is sensitive, and some of it is large enough to exhaust memory
// (v_xml_cdr routinely holds millions of rows). Excluded tables are counted
// but their rows are never read into the snapshot.
type Policy struct {
	// Exclude lists table names (exact) and prefixes (ending in "*") whose
	// rows are not captured.
	Exclude []string
	// Include overrides Exclude for specific table names.
	Include []string
}

// DefaultExclude is the default list of tables that are counted but not
// captured: history, logs, media blobs, mail queues, live state, and portal
// identities/contacts (PII and credentials). Override per table with
// Policy.Include (fusion-migrate ingest --include-table).
var DefaultExclude = []string{
	"v_xml_cdr*",           // call detail records (5.6: v_xml_cdr_json, _flow, _logs)
	"v_call_recordings",    // recording index of call audio
	"v_voicemail_messages", // voicemail audio (message_base64)
	"v_fax_files", "v_fax_logs", "v_fax_tasks", "v_fax_queue",
	"v_email*",                // outbound mail queues / logs
	"v_database_transactions", // full audit trail (row snapshots incl. secrets)
	"v_user_logs", "v_event_guard_logs", "v_emergency_logs",
	"v_conference_sessions", "v_conference_session_details",
	"v_call_center_logs",
	"v_registrations",                          // live registration state
	"v_users", "v_user_settings", "v_api_keys", // portal accounts (password hashes, API keys)
	"v_contact*", // address books (PII)
	"v_notifications",
}

// DefaultPolicy is the policy fusion-migrate ingest uses unless overridden.
func DefaultPolicy() Policy { return Policy{Exclude: append([]string(nil), DefaultExclude...)} }

// Captures reports whether the table's rows are captured.
func (p Policy) Captures(table string) bool {
	for _, t := range p.Include {
		if t == table {
			return true
		}
	}
	for _, pat := range p.Exclude {
		if strings.HasSuffix(pat, "*") {
			if strings.HasPrefix(table, strings.TrimSuffix(pat, "*")) {
				return false
			}
		} else if pat == table {
			return false
		}
	}
	return true
}

// dropColumn reports whether a column is never captured, whatever the
// table: base64-encoded media blobs (recording_base64, greeting_base64,
// message_base64, …). They are megabytes per row and media migration
// copies the files instead.
func dropColumn(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), "_base64")
}

// pruneColumns removes dropped columns from a row in place.
func pruneColumns(row map[string]string) map[string]string {
	for k := range row {
		if dropColumn(k) {
			delete(row, k)
		}
	}
	return row
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
