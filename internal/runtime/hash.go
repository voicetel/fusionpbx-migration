package runtime

import (
	"fmt"
	"strings"
)

// maxHashEntries bounds the hash table, which is part of the state that is
// written as a whole.
const maxHashEntries = 5000

// hash is mod_hash's table for the application and ${hash(…)}:
// <operation>/<realm>/<key>[/<value>]. FusionPBX keeps the last number an
// extension dialled (*870) and its last caller (*69) in it. The table is
// kept with the toggles, so it is the same for every instance and survives a
// restart, which the switch's does not.
func (e *exec) hash(args string) string {
	f := strings.SplitN(strings.TrimSpace(args), "/", 4)
	if len(f) < 3 {
		return "-ERR Usage: hash insert|insert_ifempty|select|delete|delete_ifmatch/realm/key[/value]"
	}
	op, key, value := strings.ToLower(f[0]), f[1]+"_"+f[2], ""
	if len(f) == 4 {
		value = f[3]
	}
	toggles := e.in.toggles
	toggles.mu.Lock()
	old, exists := toggles.Hash[key]
	full := len(toggles.Hash) >= maxHashEntries
	toggles.mu.Unlock()

	switch op {
	case "select":
		return old
	case "insert", "insert_ifempty":
		switch {
		case value == "":
			return "-ERR Usage: hash insert/realm/key/value"
		case exists && op == "insert_ifempty":
			return "-ERR key already exists"
		case exists && old == value, e.hashUseless(f[2], value):
			return "+OK"
		case full && !exists:
			e.note("hash: %d entries, no room for %q", maxHashEntries, key)
			return "-ERR full"
		}
		if err := toggles.change(func(t *toggleState) { t.Hash[key] = value }); err != nil {
			e.note("hash: %v", err)
		}
		return "+OK"
	case "delete", "delete_ifmatch":
		switch {
		case !exists:
			return "-ERR Not found"
		case op == "delete_ifmatch" && old != value:
			return "-ERR Doesn't match"
		}
		if err := toggles.change(func(t *toggleState) { delete(t.Hash, key) }); err != nil {
			e.note("hash: %v", err)
		}
		return "+OK"
	}
	return fmt.Sprintf("-ERR unknown operation %q", f[0])
}

// hashUseless reports entries that nothing the runtime carries out reads: the
// call's own uuid, which is for picking up and listening in on calls, and
// what redial remembers of a caller from outside.
func (e *exec) hashUseless(key, value string) bool {
	if uuid, _ := e.vars.Get("uuid"); value == uuid {
		return true
	}
	number, _ := e.vars.Get("caller_id_number")
	return e.call.Caller == nil && key == number
}
