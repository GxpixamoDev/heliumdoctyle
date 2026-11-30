// Package egg maps the reviewed Pelican Vanilla Egg to native installer and runtime profiles.
package egg

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

const Image = "ghcr.io/pelican-eggs/yolks:java_21"
const Startup = "java -Xms128M -XX:MaxRAMPercentage=95.0 -jar {{SERVER_JARFILE}}"
const scriptDigest = "c956b8ce2b68120b55200f512cfe2c3e7392722f8a8fa1169564215a98edcba0"

var jarName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,119}\.jar$`)
var version = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`)

type Script struct {
	Image              string `json:"container_image"`
	Entrypoint, Script string
}
type Launch struct {
	Jar  string
	Port int
}

func (l Launch) Valid() bool { return jarName.MatchString(l.Jar) && l.Port >= 1 && l.Port <= 65535 }

type Request struct {
	Launch
	Script
	Version          string
	Reinstall, Start bool
}

func (r Request) Validate() error {
	if !r.Launch.Valid() || !version.MatchString(r.Version) {
		return fmt.Errorf("invalid Vanilla version, jar name or allocation")
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(strings.ReplaceAll(r.Script.Script, "\r\n", "\n"))))
	if r.Image != "ghcr.io/pelican-eggs/installers:alpine" || r.Entrypoint != "ash" || fmt.Sprintf("%x", digest) != scriptDigest {
		return fmt.Errorf("unrecognized Vanilla installer image, entrypoint or script revision")
	}
	return nil
}

type Result struct {
	Attempt, State             string
	Reinstall, Start, Reported bool
}
