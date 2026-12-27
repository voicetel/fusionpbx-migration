// Package version tells which version of the tools is running.
package version

import "runtime/debug"

// String is the version go build recorded: the tag of a release, the latest
// tag with the commit for any other build of the repository.
func String() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(unknown)"
}
