package index

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Lock は索引の更新の排他ロックを取る（IDLE からの起動・定期実行・操作サービスの同期が重なっても1本ずつにする）。
// ほかのプロセスが持っていれば解放を待つ。dbPath は索引のパス。
func Lock(dbPath string) (func(), error) {
	path := dbPath + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
