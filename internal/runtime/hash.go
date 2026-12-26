package runtime

import (
	"fmt"
	"strings"
	"sync/atomic"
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
	toggles.mu.Unlock()

	switch op {
	case "select":
		return old
	case "insert", "insert_ifempty":
		if value == "" {
			return "-ERR Usage: hash insert/realm/key/value"
		}
		// Written anew on every call, mostly for nothing.
		if op == "insert" && exists && old == value || e.hashUseless(f[2], value) {
			return hashOK
		}
	case "delete", "delete_ifmatch":
	default:
		return fmt.Sprintf("-ERR unknown operation %q", f[0])
	}
	// Another call or instance may change the entry meanwhile, so the edit
	// decides. The store can repeat it later, when nobody reads the answer.
	var answer atomic.Value
	err := toggles.change(func(t *toggleState) { answer.Store(hashEdit(t.Hash, op, key, value)) })
	if err != nil {
		e.note("hash: %v", err)
	}
	result, _ := answer.Load().(string)
	if result != hashOK {
		e.note("hash %s %q: %s", op, key, result)
	}
	return result
}

const hashOK = "+OK"

// hashEdit carries out an operation that changes the table.
func hashEdit(table map[string]string, op, key, value string) string {
	old, exists := table[key]
	switch {
	case op == "insert_ifempty" && exists:
		return "-ERR key already exists"
	case strings.HasPrefix(op, "insert"):
		if !exists && len(table) >= maxHashEntries {
			return fmt.Sprintf("-ERR no room for more than %d entries", maxHashEntries)
		}
		table[key] = value
	case !exists:
		return "-ERR Not found"
	case op == "delete_ifmatch" && old != value:
		return "-ERR Doesn't match"
	default:
		delete(table, key)
	}
	return hashOK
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
