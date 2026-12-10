package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/manager"
)

type MissingDownloadFile struct {
	Destination   string `json:"destination"`
	FolderMissing bool   `json:"folderMissing"`
}

// MissingDownloadFiles checks the recorded destinations of completed tasks.
func (d *Desktop) MissingDownloadFiles(ctx context.Context, ids []string) (map[string]MissingDownloadFile, error) {
	return withManager(d, func(m *manager.Manager) (map[string]MissingDownloadFile, error) {
		missing := make(map[string]MissingDownloadFile)
		items, err := m.GetMany(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if item.Status != download.StatusCompleted {
				continue
			}
			if exists, err := downloadedOutputExists(item); err == nil && !exists {
				missing[item.ID] = MissingDownloadFile{
					Destination:   item.Destination,
					FolderMissing: downloadFolderMissing(filepath.Dir(item.Destination)),
				}
			}
		}
		return missing, nil
	})
}

func directoryOutput(item download.Item) bool {
	return item.Magnet != nil && item.Magnet.Output != nil && item.Magnet.Output.Directory
}

func downloadedOutputExists(item download.Item) (bool, error) {
	if !directoryOutput(item) {
		return downloadedFileExists(item.Destination)
	}
	info, err := os.Lstat(item.Destination)
	if isMissingPath(err) {
		return false, nil
	}
	return err == nil && info.IsDir(), err
}

func (d *Desktop) requireDownloadFile(path string) error {
	exists, err := downloadedFileExists(path)
	if err == nil && !exists {
		return errors.New(d.tr("The downloaded file no longer exists."))
	}
	return err
}

func downloadedFileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if isMissingPath(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

func downloadFolderMissing(path string) bool {
	info, err := os.Stat(path)
	return isMissingPath(err) || (err == nil && !info.IsDir())
}

func isMissingPath(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
