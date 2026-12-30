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
	re := regexp.MustCompile(`(?m)^V6_ABI_VERSION="\$\{V6_ABI_VERSION:-([^"}]+)\}"$`)
	matches := re.FindAllStringSubmatch(content, -1)
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 V6_ABI_VERSION default in %s, got %d", buildScriptPath, len(matches))
	}
	if got := matches[0][1]; got != ExpectedManifestABIVersion {
		t.Fatalf("build.sh V6_ABI_VERSION default = %q, want %q (ExpectedManifestABIVersion)", got, ExpectedManifestABIVersion)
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
	if !abiRe.MatchString(ExpectedManifestABIVersion) {
		t.Fatalf("upgrade abiVersionRegex %q rejected ExpectedManifestABIVersion %q", matches[0][1], ExpectedManifestABIVersion)
	}
	for _, bad := range []string{"", "bad abi"} {
		if abiRe.MatchString(bad) {
			t.Fatalf("upgrade abiVersionRegex %q unexpectedly accepted %q", matches[0][1], bad)
		}
	}
}
