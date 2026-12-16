package web

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Unpack 只写私有暂存目录。不能让 tar 决定权限、链接或发布路径。
func Unpack(stage, archive, id string) error {
	if !versionID.MatchString(id) {
		return fs.ErrInvalid
	}
	base := filepath.Join(stage, "releases", id)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 80<<20 {
		return fs.ErrInvalid
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	stream := &io.LimitedReader{R: gz, N: 80 << 20}
	tr := tar.NewReader(stream)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > stream.N || n >= 4097 || len(h.Name) > 512 {
			return fs.ErrInvalid
		}
		if h.Name != "SHA256SUMS" && h.Name != "admin/index.html" && h.Name != "customer/index.html" && !assetName.MatchString(h.Name) {
			return fs.ErrInvalid
		}
		name := filepath.Join(base, h.Name)
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return err
		}
		out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, tr, h.Size)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	// 构建端按 512 字节对齐；读到 gzip 尾核 CRC，拒绝附加内容。
	if n, err := io.Copy(io.Discard, stream); err != nil || n != 0 || stream.N == 0 {
		return fs.ErrInvalid
	}
	return nil
}
