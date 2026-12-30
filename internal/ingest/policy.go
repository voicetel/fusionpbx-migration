package ingest

import (
	"errors"
	"fmt"
	"slices"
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
	// Media lists, per table, the base64 columns whose audio must be
	// extracted to files during the snapshot instead of dropped. The
	// snapshot then records a media file path, never the bytes; the bytes
	// are copied out of the database so existing recordings survive a
	// migration even after the source is retired.
	Media map[string][]string
}

// DefaultExclude is the default list of tables that are counted but not
// captured: history, logs, media blobs, mail queues, live state, and portal
// identities/contacts (PII and credentials). Override per table with
// Policy.Include (fusion-migrate ingest --include-table).
var DefaultExclude = []string{
	"v_xml_cdr*",        // call detail records (5.6: v_xml_cdr_json, _flow, _logs)
	"v_call_recordings", // recording index of call audio
	"v_fax_files", "v_fax_logs", "v_fax_tasks", "v_fax_queue",
	"v_email*",                // outbound mail queues / logs
	"v_database_transactions", // full audit trail (row snapshots incl. secrets)
	"v_user_logs", "v_event_guard_logs", "v_emergency_logs",
	"v_conference_sessions", "v_conference_session_details",
	"v_call_center_logs",
	"v_registrations",                          // live registration state
	"v_users", "v_user_settings", "v_api_keys", // portal accounts (password hashes, API keys)
	"v_user_passkeys",               // portal accounts (5.7)
	"v_databases",                   // logins of other databases
	"v_settings",                    // event socket and XML RPC passwords (old versions)
	"v_messages", "v_message_media", // text messages of the customers (old versions)
	"v_contact*", // address books (PII)
	"v_notifications",
}

// DefaultMedia lists the base64 audio columns copied to files by the default
// policy. Voicemail messages and greetings, the recording library and the
// mailbox owner's recorded name are the irreplaceable part of a migration:
// their audio must leave the database, never be dropped and never be inlined
// into the IR.
var DefaultMedia = map[string][]string{
	"v_voicemail_messages":  {"message_base64", "message_intro_base64"},
	"v_voicemail_greetings": {"greeting_base64"},
	"v_voicemails":          {"voicemail_name_base64"},
	"v_recordings":          {"recording_base64"},
}

// DefaultPolicy is the policy fusion-migrate ingest uses unless overridden.
func DefaultPolicy() Policy {
	return Policy{
		Exclude: append([]string(nil), DefaultExclude...),
		Media:   DefaultMedia,
	}
}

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

// errNoAccess is the Count of a table that the database login may not read.
var errNoAccess = errors.New("ingest: no permission to read the table")

// checkAccess refuses a login that may not read a table the policy captures.
// One that is only counted may stay closed to it.
func (p Policy) checkAccess(denied map[string]bool) error {
	var tables []string
	for t := range denied {
		if p.Captures(t) {
			tables = append(tables, t)
		}
	}
	if len(tables) == 0 {
		return nil
	}
	slices.Sort(tables)
	return fmt.Errorf("ingest: the database login may not read %s: grant it SELECT on them, or leave them out with --exclude-table", strings.Join(tables, ", "))
}

// mediaColumns returns the base64 columns of table that must be extracted
// to files rather than dropped (nil for most tables).
func (p Policy) mediaColumns(table string) []string {
	if p.Media == nil {
		return nil
	}
	return p.Media[table]
}

// dropColumn reports whether a column is never captured as text: base64
// media blobs (recording_base64, greeting_base64, message_base64, …). They
// are megabytes per row. A base64 column in the table's media set is NOT
// dropped — its bytes are extracted to a file and the column becomes the
// file path.
func dropColumn(media []string, name string) bool {
	if !strings.HasSuffix(strings.ToLower(name), "_base64") {
		return false
	}
	for _, m := range media {
		if strings.EqualFold(m, name) {
			return false
		}
	}
	return true
}

// droppedColumns records by table which columns were not captured.
type droppedColumns map[string][]string

// note sorts out the columns of a table.
func (d droppedColumns) note(table string, media, columns []string) {
	d[table] = nil
	for _, c := range columns {
		if dropColumn(media, c) {
			d[table] = append(d[table], c)
		}
	}
}

// DroppedColumns implements Source.
func (d droppedColumns) DroppedColumns(table string) []string { return d[table] }

// pruneColumns removes dropped columns from a row in place. media lists the
// table's extract-to-file base64 columns, which are kept.
func pruneColumns(media []string, row map[string]string) map[string]string {
	for k := range row {
		if dropColumn(media, k) {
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
