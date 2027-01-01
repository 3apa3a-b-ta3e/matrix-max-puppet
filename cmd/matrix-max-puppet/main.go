// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package main

import (
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/connector"
)

// Information to find out exactly which commit the bridge was built from.
// These are filled at build time with the -X linker flag.
var (
	Tag       = "unknown"
	Commit    = "unknown"
	BuildTime = "unknown"
)

func main() {
	m := mxmain.BridgeMain{
		Name:        "matrix-max-puppet",
		URL:         "https://github.com/3apa3a-b-ta3e/matrix-max-puppet",
		Description: "A Matrix-MAX puppeting bridge.",
		Version:     "0.1.0", // to release: raise it, and add a section to CHANGELOG.md
		Connector:   &connector.MaxConnector{},
	}
	m.InitVersion(Tag, Commit, BuildTime)
	m.Run()
}
