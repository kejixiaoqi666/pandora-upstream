package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func manifestID(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func (d pdndDist) marker(version string) string {
	return filepath.Join(d.store, "withdrawn", "version-"+version)
}

func (d pdndDist) withdrawn(version string) bool {
	_, err := os.Lstat(d.marker(version))
	return !errors.Is(err, os.ErrNotExist)
}

// OpenPdndDownload 只允许安装入口省略摘要。固定地址失效时不回落到正在发布的包。
func (s *Service) OpenPdndDownload(ctx context.Context, name, query string) (*PdndArtifact, error) {
	d := s.pdnd
	if d.dir == "" || !PdndArtifactAllowed(name) {
		return nil, errPdndArtifactMissing
	}
	id := strings.TrimPrefix(query, "manifest=")
	if query != "" {
		if id == query || !sha256Hex.MatchString(id) {
			return nil, errPdndArtifactMissing
		}
		d.dir = filepath.Join(d.store, id)
		d.files = nil
	}
	a, err := d.openArtifact(ctx, name)
	if err != nil {
		return nil, err
	}
	raw, ok := d.readSmall(ctx, PdndManifestFile, pdndManifestMaxBytes)
	if !ok && query == "" {
		// 没有清单的旧安装目录仍可用；清单存在却不可读时不能放行。
		_, storeErr := os.Lstat(filepath.Join(d.store, "withdrawn"))
		if _, statErr := os.Lstat(filepath.Join(d.dir, PdndManifestFile)); errors.Is(statErr, os.ErrNotExist) && errors.Is(storeErr, os.ErrNotExist) {
			return a, nil
		}
	}
	version, _, arts, valid := parsePdndManifest(raw)
	art := arts[strings.TrimPrefix(name, "pandora-native-")]
	if !valid || (id != "" && manifestID(raw) != id) || art.SHA256 != a.SHA256 || d.withdrawn(version) {
		_ = a.File.Close()
		return nil, errPdndArtifactMissing
	}
	return a, nil
}

// 第一次建任务前复制，校验暂存副本后整体发布。安装目录换版、收轮都不改旧地址。
func (s *Service) pin(ctx context.Context, t PdndTarget) (string, error) {
	s.archive.Lock()
	defer s.archive.Unlock()
	d := s.pdnd
	id := manifestID(t.Manifest)
	dest := filepath.Join(d.store, id)
	if err := os.MkdirAll(d.store, 0700); err != nil {
		return "", err
	}
	if _, err := os.Stat(dest); errors.Is(err, os.ErrNotExist) {
		tmp, err := os.MkdirTemp(d.store, ".stage-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		for name, data := range map[string][]byte{PdndManifestFile: t.Manifest, PdndSignatureFile: t.Signature} {
			if err := os.WriteFile(filepath.Join(tmp, name), data, 0600); err != nil {
				return "", err
			}
		}
		for _, art := range t.Artifacts {
			if art.Available {
				if err := d.copyBinary(tmp, art); err != nil {
					return "", err
				}
			}
		}
		if err := os.Rename(tmp, dest); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	d.dir = dest
	d.files = nil
	raw, _ := d.readSmall(ctx, PdndManifestFile, pdndManifestMaxBytes)
	sig, _ := d.readSmall(ctx, PdndSignatureFile, pdndSignatureMaxBytes)
	if !bytes.Equal(raw, t.Manifest) || !bytes.Equal(sig, t.Signature) {
		return "", errors.New("归档清单或签名不一致")
	}
	for _, art := range t.Artifacts {
		if !art.Available {
			continue
		}
		a, err := d.openArtifact(ctx, art.File)
		if err != nil {
			return "", err
		}
		_ = a.File.Close()
		if a.SHA256 != art.SHA256 {
			return "", errors.New("归档程序摘要不一致")
		}
	}
	return id, nil
}

func (d pdndDist) copyBinary(tmp string, art PdndTargetArtifact) error {
	src, err := os.OpenInRoot(d.dir, art.File)
	if err != nil {
		return err
	}
	defer src.Close()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer root.Close()
	dst, err := root.OpenFile(art.File, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, h), src)
	if closeErr := dst.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != art.SHA256 {
		return errors.New("保存节点程序时摘要变化")
	}
	return nil
}

// WithdrawPdnd 只停止分发，不改任务状态。原任务由节点回报、Hello 和超时巡检收尾。
func (s *Service) WithdrawPdnd(ctx context.Context, version string) error {
	if !pdndVersionPattern.MatchString(version) {
		return errs.Invalid(map[string]string{"version": "请指定节点版本号"})
	}
	s.publication.Lock()
	defer s.publication.Unlock()
	d := s.pdnd
	if d.dir == "" {
		return errs.New(errs.Unavailable)
	}
	if !d.knownVersion(ctx, version) {
		return errs.Newf(errs.NotFound, "没有找到这个节点版本")
	}
	if err := os.MkdirAll(d.marker(version), 0700); err != nil {
		return errs.Wrap(errs.Unavailable, err)
	}
	// 记审计失败也不重新放开下载，允许重试。
	return s.audit.Write(ctx, auditsvc.Event{Action: "server.version_withdrawn", ResourceType: "server_set", Data: map[string]any{"target_version": version}})
}

func (d pdndDist) knownVersion(ctx context.Context, version string) bool {
	raw, _ := d.readSmall(ctx, PdndManifestFile, pdndManifestMaxBytes)
	if v, _, _, ok := parsePdndManifest(raw); ok && v == version {
		return true
	}
	entries, err := os.ReadDir(d.store)
	if err != nil {
		return false
	}
	d.files = nil
	for _, e := range entries {
		if !e.IsDir() || !sha256Hex.MatchString(e.Name()) {
			continue
		}
		d.dir = filepath.Join(d.store, e.Name())
		raw, _ = d.readSmall(ctx, PdndManifestFile, pdndManifestMaxBytes)
		if v, _, _, ok := parsePdndManifest(raw); ok && v == version && manifestID(raw) == e.Name() {
			return true
		}
	}
	return false
}
