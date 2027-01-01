package config

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
)

// PlatformVersion is the canonical tagged version of github.com/jaymart1983/homelab-ops/platform.
const PlatformVersion = "v0.13.1"

var (
	// AppCommit may optionally be stamped at build time via -ldflags
	// "-X github.com/jaymart1983/homelab-ops/platform/pkg/config.AppCommit=<sha>".
	AppCommit = ""
	// AppVersion may optionally be stamped at build time via -ldflags
	// "-X github.com/jaymart1983/homelab-ops/platform/pkg/config.AppVersion=<ver>".
	AppVersion = ""
)

// BuildMetadata holds non-sensitive runtime build/version information exposed on /auth/config and /api/me.
type BuildMetadata struct {
	Version         string `json:"version"`
	AppCommit       string `json:"app_commit"`
	AppVersion      string `json:"app_version"`
	PlatformVersion string `json:"platform_version"`
}

func shortCommit(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func runtimeVCSRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return strings.TrimSpace(setting.Value)
		}
	}
	return ""
}

// BuildInfo returns the active deployed version metadata using env vars (APP_COMMIT / GIT_COMMIT,
// APP_VERSION), optional ldflags overrides, and Go runtime vcs.revision fallback.
func BuildInfo() BuildMetadata {
	return BuildInfoFrom(os.LookupEnv, runtimeVCSRevision())
}

// BuildInfoFrom builds version metadata from a custom env lookup and vcsRevision string (ideal for tests).
func BuildInfoFrom(lookup func(string) (string, bool), vcsRevision string) BuildMetadata {
	get := func(k string) string {
		if lookup == nil {
			return ""
		}
		if v, ok := lookup(k); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	commit := get("APP_COMMIT")
	if commit == "" {
		commit = get("GIT_COMMIT")
	}
	if commit == "" {
		commit = strings.TrimSpace(AppCommit)
	}
	if commit == "" {
		commit = strings.TrimSpace(vcsRevision)
	}
	commit = shortCommit(commit)

	appVer := get("APP_VERSION")
	if appVer == "" {
		appVer = strings.TrimSpace(AppVersion)
	}

	label := PlatformVersion
	switch {
	case appVer != "" && commit != "":
		label = fmt.Sprintf("%s · %s (%s)", appVer, PlatformVersion, commit)
	case appVer != "":
		label = fmt.Sprintf("%s · %s", appVer, PlatformVersion)
	case commit != "":
		label = fmt.Sprintf("%s (%s)", PlatformVersion, commit)
	}

	return BuildMetadata{
		Version:         label,
		AppCommit:       commit,
		AppVersion:      appVer,
		PlatformVersion: PlatformVersion,
	}
}
