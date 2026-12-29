package patcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// store reads and replaces the bundle index of one game, wherever its resources are kept.
type store interface {
	readIndex() ([]byte, error)
	readBundle(name string) ([]byte, error)

	// stage writes a new index and overlay (nil if there is none) without affecting the game, and
	// returns a view of the resources as they will be. It calls save once state has everything
	// needed to undo the change.
	stage(index, overlay []byte, state *backupState, save func() error) (store, error)
	// commit makes the staged resources live. It calls ready right before the point of no return.
	commit(state *backupState, ready func() error) error
	// revert undoes a commit, with the same use of ready.
	revert(state *backupState, ready func() error) error
	// cleanup removes what a run left behind. The live index must not be the patched one.
	cleanup(state *backupState) error

	close() error
}

func (g *Game) openStore() (store, error) {
	if g.Standalone {
		return openPack(g.resources)
	}
	revision, err := readRevision(g.resources)
	return &looseStore{Game: g, index: g.resources, revision: revision}, err
}

// looseStore keeps every bundle in its own file, as Steam installs them.
type looseStore struct {
	*Game
	index    string
	revision fileRevision // of the live index when the store was opened
}

func (s *looseStore) readIndex() ([]byte, error) { return os.ReadFile(s.index) }

func (s *looseStore) readBundle(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.bundles, name+bundleSuffix))
}

func (s *looseStore) stage(index, overlay []byte, state *backupState, save func() error) (store, error) {
	original, err := s.readIndex()
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(s.backupIndex, original); err != nil {
		return nil, err
	}
	if err := verifySHA256(s.backupIndex, state.OriginalIndexSHA256, "原版 _.index.bin 備份校驗失敗"); err != nil {
		return nil, err
	}
	if overlay != nil {
		if err := writeFileAtomic(s.overlay, overlay); err != nil {
			return nil, err
		}
	}
	if err := writeFileAtomic(s.staged, index); err != nil {
		return nil, err
	}
	return &looseStore{Game: s.Game, index: s.staged}, save()
}

func (s *looseStore) commit(_ *backupState, ready func() error) error {
	if err := ready(); err != nil {
		return err
	}
	current, err := readRevision(s.index)
	if err != nil {
		return err
	}
	if current != s.revision {
		return fmt.Errorf("處理期間檔案發生變動（可能 Steam 正在更新）：%s", s.index)
	}
	return os.Rename(s.staged, s.index)
}

func (s *looseStore) revert(state *backupState, ready func() error) error {
	backup, err := os.ReadFile(s.backupIndex)
	if err != nil {
		return fmt.Errorf("找不到原版索引備份檔：%w", err)
	}
	if sha256Hex(backup) != state.OriginalIndexSHA256 {
		return errors.New("原版索引備份檔校驗不符，已停止還原以避免覆蓋損毀資料。")
	}
	if err := writeFileAtomic(s.staged, backup); err != nil {
		return err
	}
	if err := verifySHA256(s.staged, state.OriginalIndexSHA256, "還原暫存檔校驗不符"); err != nil {
		return err
	}
	return s.commit(state, ready)
}

func (s *looseStore) cleanup(*backupState) error { return os.RemoveAll(s.overlayDir) }

func (s *looseStore) close() error { return nil }

func verifySHA256(path, want, message string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if sha256Hex(raw) != want {
		return errors.New(message)
	}
	return nil
}

// fileRevision identifies one exact version of a file on disk.
type fileRevision struct {
	dev          int32
	ino          uint64
	size         int64
	mtime, ctime syscall.Timespec
}

func readRevision(path string) (fileRevision, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileRevision{}, err
	}
	if !info.Mode().IsRegular() {
		return fileRevision{}, fmt.Errorf("目標不是一般檔案：%s", path)
	}
	st := info.Sys().(*syscall.Stat_t)
	return fileRevision{st.Dev, st.Ino, st.Size, st.Mtimespec, st.Ctimespec}, nil
}
