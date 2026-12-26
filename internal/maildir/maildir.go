// Package maildir はローカルの Maildir ミラー（mbsync が作るもの）を読む。
//
// フォルダの配置は 2 通りに対応する：
//   - mbsync の SubFolders Verbatim：ルート/INBOX、ルート/Magazine/Sexy のような入れ子のディレクトリ
//   - Maildir++：ルート/.Magazine.Sexy のようなドット始まりのディレクトリ（ルート自体が INBOX）
//
// ファイル名・フォルダ名は修正UTF-7・空白・& を含みうる。シェルは経由しない。
package maildir

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Folder はメールボックス1つ。
type Folder struct {
	Path string // ルートからの相対パス（区切りは /）。DB のキー。例: "INBOX", "Magazine/Sexy"
	Name string // 表示名（修正UTF-7 をデコードし、区切りを / にしたもの）
	Dir  string // 絶対パス
}

// Entry は Maildir 内のメール1通。
type Entry struct {
	Key   string // フラグを除いたファイル名（フラグが変わっても同じ）
	Rel   string // ルートからの相対パス
	Sub   string // "cur" / "new"
	Flags string // Maildir のフラグ（例: "FS"）。new/ にあるものは空
	UID   uint32 // mbsync のファイル名の ,U=<uid>。無ければ 0
}

// Seen などのフラグ判定。
func (e Entry) Seen() bool    { return strings.ContainsRune(e.Flags, 'S') }
func (e Entry) Flagged() bool { return strings.ContainsRune(e.Flags, 'F') }

// ListFolders はルート以下のメールボックスを列挙する。
func ListFolders(root string) ([]Folder, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var out []Folder
	if isMaildir(root) {
		out = append(out, Folder{Path: "INBOX", Name: "INBOX", Dir: root})
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 読めないディレクトリは飛ばす
		}
		if !d.IsDir() || p == root {
			return nil
		}
		base := d.Name()
		if base == "cur" || base == "new" || base == "tmp" {
			return filepath.SkipDir
		}
		if !isMaildir(p) {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		name := rel
		if strings.HasPrefix(base, ".") && !strings.Contains(rel, "/") {
			// Maildir++: ".Magazine.Sexy" → "Magazine/Sexy"（INBOX 配下として扱う慣習もあるが、表示は素直に）
			name = strings.ReplaceAll(strings.TrimPrefix(base, "."), ".", "/")
		}
		out = append(out, Folder{Path: rel, Name: DecodeMUTF7Path(name), Dir: p})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Path == "INBOX") != (out[j].Path == "INBOX") {
			return out[i].Path == "INBOX"
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

func isMaildir(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "cur"))
	return err == nil && st.IsDir()
}

var uidRe = regexp.MustCompile(`,U=([0-9]+)`)

// ParseFilename はファイル名からキー・フラグ・UID を取り出す。
// 情報部の区切りは ":2,"（標準）のほか、Windows 互換の ";2," や "!2," も受け付ける。
func ParseFilename(name string) (key, flags string, uid uint32) {
	key = name
	for _, sep := range []string{":2,", ";2,", "!2,"} {
		if i := strings.LastIndex(name, sep); i >= 0 {
			key = name[:i]
			flags = name[i+len(sep):]
			break
		}
	}
	if m := uidRe.FindStringSubmatch(key); m != nil {
		if n, err := strconv.ParseUint(m[1], 10, 32); err == nil {
			uid = uint32(n)
		}
	}
	return key, flags, uid
}

// PathSeen は、メールのパス（Entry.Rel）が既読を表しているかを返す。new/ にあるものは未読。
func PathSeen(rel string) bool {
	dir, name := path.Split(rel)
	if path.Base(dir) == "new" {
		return false
	}
	_, flags, _ := ParseFilename(name)
	return strings.ContainsRune(flags, 'S')
}

// List はフォルダ内のメール（cur/ と new/）を列挙する。同じキーが両方にあれば cur/ を優先する。
func List(root string, f Folder) ([]Entry, error) {
	seen := map[string]int{}
	var out []Entry
	for _, sub := range []string{"cur", "new"} {
		ents, err := os.ReadDir(filepath.Join(f.Dir, sub))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, de := range ents {
			name := de.Name()
			if strings.HasPrefix(name, ".") || de.IsDir() {
				continue
			}
			key, flags, uid := ParseFilename(name)
			if sub == "new" {
				flags = ""
			}
			if _, dup := seen[key]; dup {
				continue
			}
			rel, err := filepath.Rel(root, filepath.Join(f.Dir, sub, name))
			if err != nil {
				return nil, err
			}
			seen[key] = len(out)
			out = append(out, Entry{Key: key, Rel: filepath.ToSlash(rel), Sub: sub, Flags: flags, UID: uid})
		}
	}
	return out, nil
}
