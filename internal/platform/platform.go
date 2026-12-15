// Package platform detects the host operating system flavour so modules can
// pick an implementation that matches how the host is managed.
package platform

import (
	"os"
	"os/exec"
	"runtime"
	"sync"
)

// truenasVersionFile exists on TrueNAS (SCALE and 25.04+) and holds the
// release string, e.g. "25.10.0".
const truenasVersionFile = "/etc/version"

var (
	truenasOnce   sync.Once
	truenasResult bool
)

// IsTrueNAS reports whether the agent runs on a TrueNAS host. TrueNAS is
// Debian based and reports ID=debian in /etc/os-release, so that file cannot
// be used to tell it apart from a regular Debian install. The result is
// computed once and cached.
func IsTrueNAS() bool {
	truenasOnce.Do(func() {
		truenasResult = detectTrueNAS(truenasVersionFile, exec.LookPath)
	})
	return truenasResult
}

// detectTrueNAS requires both the version file and the midclt middleware
// client, so a stray /etc/version on another distro does not match.
func detectTrueNAS(versionFile string, lookPath func(string) (string, error)) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := os.Stat(versionFile); err != nil {
		return false
	}
	_, err := lookPath("midclt")
	return err == nil
}
