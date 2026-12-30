package v6core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestValidateManifestABI(t *testing.T) {
	got, err := ValidateManifestABI(ExpectedManifestABIVersion)
	if err != nil {
		t.Fatalf("ValidateManifestABI(%q) failed: %v", ExpectedManifestABIVersion, err)
	}
	if got != ExpectedABIVersion {
		t.Fatalf("ValidateManifestABI(%q) = %q, want %q", ExpectedManifestABIVersion, got, ExpectedABIVersion)
	}

	invalid := []string{
		"",
		"v6-abi-2",
		ExpectedABIVersion, // 清单标识不能直接混填二进制十六进制 ABI
		" v6-abi-1",
		"v6-abi-1 ",
		"bad abi",
	}
	for _, raw := range invalid {
		if _, err := ValidateManifestABI(raw); err == nil {
			t.Fatalf("ValidateManifestABI(%q) expected error, got nil", raw)
		}
	}
}

func TestReleaseBuildDefaultABIMatchesV6Core(t *testing.T) {
	buildScriptPath := filepath.Join("..", "release", "build.sh")
	data, err := os.ReadFile(buildScriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", buildScriptPath, err)
	}
	content := strings.ReplaceAll(string(data), "\r\n", "\n")

	defaultRe := regexp.MustCompile(`(?m)^V6_ABI_VERSION="\$\{V6_ABI_VERSION:-([^"}]+)\}"$`)
	defaultMatches := defaultRe.FindAllStringSubmatch(content, -1)
	if len(defaultMatches) != 1 {
		t.Fatalf("expected exactly 1 V6_ABI_VERSION default in %s, got %d", buildScriptPath, len(defaultMatches))
	}
	if got := defaultMatches[0][1]; got != ExpectedManifestABIVersion {
		t.Fatalf("build.sh V6_ABI_VERSION default = %q, want %q (ExpectedManifestABIVersion)", got, ExpectedManifestABIVersion)
	}

	caseRe := regexp.MustCompile(`(?ms)^  case "\$\{V6_ABI_VERSION\}" in\n(.*?)^  esac$`)
	caseMatches := caseRe.FindAllStringSubmatch(content, -1)
	if len(caseMatches) != 1 {
		t.Fatalf("expected exactly 1 V6_ABI_VERSION allowlist case block in %s, got %d", buildScriptPath, len(caseMatches))
	}
	entryRe := regexp.MustCompile(`(?m)^\s*([A-Za-z0-9._+-]+)\)\s*;;\s*$`)
	entryMatches := entryRe.FindAllStringSubmatch(caseMatches[0][1], -1)
	if len(entryMatches) == 0 {
		t.Fatalf("no allowlist entries found in V6_ABI_VERSION case block of %s", buildScriptPath)
	}
	allowed := make(map[string]bool, len(entryMatches))
	for _, m := range entryMatches {
		key := m[1]
		if _, ok := manifestABIToBinaryABI[key]; !ok {
			t.Fatalf("build.sh allowlist entry %q missing from manifestABIToBinaryABI", key)
		}
		allowed[key] = true
	}
	if !allowed[ExpectedManifestABIVersion] {
		t.Fatalf("build.sh allowlist does not include ExpectedManifestABIVersion %q", ExpectedManifestABIVersion)
	}
	for key := range manifestABIToBinaryABI {
		if !allowed[key] {
			t.Fatalf("manifestABIToBinaryABI key %q missing from build.sh allowlist", key)
		}
	}
}

func TestUpgradeManifestABIRegexAcceptsExpectedManifestABI(t *testing.T) {
	manifestPath := filepath.Join("..", "upgrade", "manifest.go")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	re := regexp.MustCompile("(?m)abiVersionRegex\\s*=\\s*regexp\\.MustCompile\\(`([^`]+)`\\)")
	matches := re.FindAllStringSubmatch(content, -1)
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 abiVersionRegex in %s, got %d", manifestPath, len(matches))
	}
	abiRe, err := regexp.Compile(matches[0][1])
	if err != nil {
		t.Fatalf("compile abiVersionRegex %q: %v", matches[0][1], err)
	}
	hexABIRe := regexp.MustCompile(`^0x[0-9a-fA-F]{8}$`)
	if !hexABIRe.MatchString(ExpectedABIVersion) {
		t.Fatalf("ExpectedABIVersion %q is not a valid 0x 8-hex-digit ABI string", ExpectedABIVersion)
	}
	if len(manifestABIToBinaryABI) == 0 {
		t.Fatal("manifestABIToBinaryABI must not be empty")
	}
	for manifestABI, wantBinABI := range manifestABIToBinaryABI {
		if !abiRe.MatchString(manifestABI) {
			t.Fatalf("upgrade abiVersionRegex %q rejected manifest ABI %q", matches[0][1], manifestABI)
		}
		if !hexABIRe.MatchString(wantBinABI) {
			t.Fatalf("manifestABIToBinaryABI[%q] = %q is not a valid 0x 8-hex-digit ABI string", manifestABI, wantBinABI)
		}
		gotBinABI, err := ValidateManifestABI(manifestABI)
		if err != nil {
			t.Fatalf("ValidateManifestABI(%q) failed: %v", manifestABI, err)
		}
		if gotBinABI != wantBinABI {
			t.Fatalf("ValidateManifestABI(%q) = %q, want %q", manifestABI, gotBinABI, wantBinABI)
		}
	}
	for _, bad := range []string{"", "bad abi"} {
		if abiRe.MatchString(bad) {
			t.Fatalf("upgrade abiVersionRegex %q unexpectedly accepted %q", matches[0][1], bad)
		}
	}
}
