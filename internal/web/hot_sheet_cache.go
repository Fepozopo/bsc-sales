// This file handles private, reusable copies of generated Hot Sheet workbooks.
package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
)

// hotSheetCacheVersion separates cached files when workbook output changes.
const hotSheetCacheVersion = "1"

// HotSheetCache identifies the private directory and reporting database used
// for generated workbooks. An empty Directory disables the cache.
type HotSheetCache struct {
	Directory    string
	DatabasePath string
}

// path ensures the cache directory is private and returns the filename for the
// authorized product line and the inventory and invoice revisions it represents.
func (cache HotSheetCache) path(line string, snapshot salesdb.InventorySnapshot, invoiceRevision string) (string, error) {
	if err := os.MkdirAll(cache.Directory, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(cache.Directory)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("cache directory must be owner-only")
	}
	revision := sha256.Sum256([]byte(strings.Join([]string{
		hotSheetCacheVersion, cache.DatabasePath, snapshot.ReportDate, snapshot.ImportedAt, invoiceRevision,
	}, "\n")))
	return filepath.Join(cache.Directory, fmt.Sprintf("%s-%x.xlsx", line, revision)), nil
}

// saveHotSheetCache publishes data atomically at path and removes previous
// revisions of the same line. The caller holds the Hot Sheet download slot.
func saveHotSheetCache(path, line string, data []byte) error {
	dir := filepath.Dir(path)
	// CreateTemp makes an owner-only file. Rename only after the full workbook
	// is written and closed so requests never see a partial attachment.
	file, err := os.CreateTemp(dir, ".workbook-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	current := filepath.Base(path)
	for _, file := range files {
		name := file.Name()
		key, sameLine := strings.CutPrefix(name, line+"-")
		key, workbook := strings.CutSuffix(key, ".xlsx")
		if name == current || !sameLine || !workbook || len(key) != sha256.Size*2 || !file.Type().IsRegular() {
			continue
		}
		if _, err := hex.DecodeString(key); err != nil {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
