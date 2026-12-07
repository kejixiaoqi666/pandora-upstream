package dbbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPathTraversalViaSymlinkDotDotRejectedDeepHunt(t *testing.T) {
	sealTestTrustCurrentUser(t)

	safeDir := secureTempDir(t)
	evilDir := t.TempDir()
	evilSub := filepath.Join(evilDir, "nested")
	if err := os.Mkdir(evilSub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink inside safeDir pointing to evilDir/nested:
	// lexically filepath.Dir(safeDir+"/link/../X") == safeDir,
	// whereas the OS resolves safeDir/link -> evilDir/nested -> .. -> evilDir/X!
	linkInSafe := filepath.Join(safeDir, "link")
	if err := os.Symlink(evilSub, linkInSafe); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	// 1) openSecureRegular / readPrivateFile must reject safeDir/link/../secret
	evilSecret := filepath.Join(evilDir, "secret")
	if err := os.WriteFile(evilSecret, []byte("untrusted-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	traversalSecret := safeDir + "/link/../secret"
	if _, err := readPrivateFile(traversalSecret, 64); err == nil {
		t.Errorf("readPrivateFile(%q) escaped safeDir into evilDir and succeeded", traversalSecret)
	}

	// 2) VerifyLocalPair must reject traversal paths
	evilArchive := filepath.Join(evilDir, "pandora-postgres-20260801T031700Z.dump.age")
	payload := []byte("fake-encrypted-archive")
	if err := os.WriteFile(evilArchive, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	evilChecksum := evilArchive + ".sha256"
	if err := os.WriteFile(evilChecksum, []byte(hex.EncodeToString(sum[:])+"  "+filepath.Base(evilArchive)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	traversalArchive := safeDir + "/link/../" + filepath.Base(evilArchive)
	traversalChecksum := traversalArchive + ".sha256"
	if _, err := VerifyLocalPair(traversalArchive, traversalChecksum); err == nil {
		t.Errorf("VerifyLocalPair(%q) escaped safeDir into evilDir and succeeded", traversalArchive)
	}

	// 3) SealLocalBackup must not write a seal outside safeDir via link/..
	keyDir := secureTempDir(t)
	identityPath := writeIdentity(t, keyDir, "backup-age.key", sealFixtureKey+"\n")
	if _, err := SealLocalBackup(traversalArchive, traversalChecksum, identityPath, sealFixtureRecipient); err == nil {
		t.Errorf("SealLocalBackup(%q) escaped safeDir and wrote seal into evilDir", traversalArchive)
	}
	if _, err := os.Stat(evilArchive + ".seal"); err == nil {
		t.Errorf("SealLocalBackup left seal file in evilDir: %s", evilArchive+".seal")
	}

	// 4) InitializeManifestSigningKey must not create key outside safeDir via link/..
	traversalSeed := safeDir + "/link/../manifest.seed"
	if _, err := InitializeManifestSigningKey(traversalSeed); err == nil {
		t.Errorf("InitializeManifestSigningKey(%q) escaped safeDir into evilDir", traversalSeed)
	}
	if _, err := os.Stat(filepath.Join(evilDir, "manifest.seed")); err == nil {
		t.Errorf("InitializeManifestSigningKey wrote seed into evilDir")
	}

	// 5) LoadWebDAVRuntimeConfig & ReplicateTrustedCheckpoint must reject traversal in CheckpointReplicationHook
	withCheckpointHookRoot(t, safeDir)
	evilHook := filepath.Join(evilDir, "evil-hook")
	if err := os.WriteFile(evilHook, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	passwordPath := filepath.Join(safeDir, "webdav.password")
	if err := os.WriteFile(passwordPath, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	traversalHook := safeDir + "/link/../evil-hook"
	cfg := WebDAVFileConfig{
		Endpoint:                  "https://public.example",
		BasePath:                  "/pandora",
		Username:                  "backup",
		PasswordFile:              passwordPath,
		ManifestSigningKeyFile:    filepath.Join(safeDir, "manifest.seed"),
		ManifestCheckpointFile:    filepath.Join(safeDir, "latest.manifest.json"),
		CheckpointReplicationHook: traversalHook,
	}
	raw, _ := json.Marshal(cfg)
	configPath := filepath.Join(safeDir, "backup-webdav.json")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	resolver := staticResolver{"public.example": {netip.MustParseAddr("8.8.8.8")}}
	if _, err := loadWebDAVRuntimeConfig(context.Background(), resolver, configPath); err == nil {
		t.Errorf("loadWebDAVRuntimeConfig accepted traversal CheckpointReplicationHook %q", traversalHook)
	}
	if err := ReplicateTrustedCheckpoint(context.Background(), traversalHook, cfg.ManifestCheckpointFile); err == nil {
		t.Errorf("ReplicateTrustedCheckpoint accepted traversal hook %q", traversalHook)
	}
}

func TestArtifactPermissionsAndNoTempFilesLeftOnFailureDeepHunt(t *testing.T) {
	sealTestTrustCurrentUser(t)

	dir := secureTempDir(t)
	seedPath := filepath.Join(dir, "manifest.seed")
	if _, err := InitializeManifestSigningKey(seedPath); err != nil {
		t.Fatalf("InitializeManifestSigningKey: %v", err)
	}
	info, err := os.Stat(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("seed perm = %#o, want 0600", perm)
	}

	// Create valid pair and commit checkpoint; verify 0600 and no leftover .tmp.* files.
	archive, checksum := writeSealFixture(t, dir, "20261015T010203Z", []byte("ciphertext-payload"))
	pair, err := VerifyLocalPair(archive, checksum)
	if err != nil {
		t.Fatalf("VerifyLocalPair: %v", err)
	}
	checkpointPath := filepath.Join(dir, "latest.manifest.json")
	tx, err := BeginManifestTransaction(pair, seedPath, checkpointPath)
	if err != nil {
		t.Fatalf("BeginManifestTransaction: %v", err)
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Close()
		t.Fatalf("Commit: %v", err)
	}
	if err := tx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cpInfo, err := os.Stat(checkpointPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := cpInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("checkpoint perm = %#o, want 0600", perm)
	}

	// Force writeSecureAtomic failure by placing a non-empty directory at target path
	// and verify no .tmp.* file remains afterward.
	blockerDir := filepath.Join(dir, "blocked-checkpoint")
	if err := os.Mkdir(blockerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockerDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecureAtomic(blockerDir, []byte("data")); err == nil {
		t.Fatal("writeSecureAtomic unexpectedly overwrote non-empty directory")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("leftover temporary file after writeSecureAtomic failure: %s", e.Name())
		}
	}
}
