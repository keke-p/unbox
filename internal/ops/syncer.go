package ops

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Syncer は操作のあとに、該当フォルダだけを同期（mbsync）して索引する。
//
// 同じフォルダへの依頼が続いたら、まとめて1回にする（既読を続けて付けたときなど）。
// 実行中に来た依頼は、実行が終わったあともう1回だけ実行する。
type Syncer struct {
	// Command は同期のコマンド。"{folder}" はローカルのフォルダのパスに置き換える。
	// シェルを経由せず、引数を配列のまま実行する（SPEC 12章）。空なら同期しない。
	Command []string
	// Index は同期のあとにフォルダを索引する。
	Index   func(ctx context.Context, folder string) error
	Timeout time.Duration

	mu      sync.Mutex
	folders map[string]*folderSync
}

type folderSync struct {
	reqGen, doneGen uint64
	running         bool
	lastErr         error
	done            chan struct{}
}

// Sync はフォルダの同期を依頼する。wait なら、この依頼を含む同期が終わるまで待つ。
func (s *Syncer) Sync(ctx context.Context, folder string, wait bool) error {
	s.mu.Lock()
	if s.folders == nil {
		s.folders = map[string]*folderSync{}
	}
	f := s.folders[folder]
	if f == nil {
		f = &folderSync{done: make(chan struct{})}
		s.folders[folder] = f
	}
	f.reqGen++
	my := f.reqGen
	if !f.running {
		f.running = true
		go s.loop(folder, f)
	}
	for wait && f.doneGen < my {
		ch := f.done
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
	}
	err := f.lastErr
	s.mu.Unlock()
	if !wait {
		return nil
	}
	return err
}

func (s *Syncer) loop(folder string, f *folderSync) {
	s.mu.Lock()
	for f.doneGen < f.reqGen {
		target := f.reqGen
		s.mu.Unlock()
		err := s.run(folder)
		if err != nil {
			log.Printf("sync %s: %v", folder, err)
		}
		s.mu.Lock()
		f.doneGen = target
		f.lastErr = err
		close(f.done)
		f.done = make(chan struct{})
	}
	f.running = false
	s.mu.Unlock()
}

func (s *Syncer) run(folder string) error {
	timeout := s.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if len(s.Command) > 0 {
		args := make([]string, len(s.Command))
		for i, a := range s.Command {
			args[i] = strings.ReplaceAll(a, "{folder}", folder)
		}
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(lastLine(stderr.String())))
		}
	}
	if s.Index != nil {
		return s.Index(ctx, folder)
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
