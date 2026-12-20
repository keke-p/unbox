package maildir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMUTF7(t *testing.T) {
	cases := map[string]string{
		"&MLQw33ux-":    "ゴミ箱",
		"&kAFP4W4IMH8-": "送信済み",
		"Sent Messages": "Sent Messages",
		"A&-B":          "A&B",
	}
	for enc, dec := range cases {
		if got := DecodeMUTF7(enc); got != dec {
			t.Errorf("Decode(%q) = %q, want %q", enc, got, dec)
		}
		if got := EncodeMUTF7(dec); got != enc {
			t.Errorf("Encode(%q) = %q, want %q", dec, got, enc)
		}
	}
}

func TestParseFilename(t *testing.T) {
	key, flags, uid := ParseFilename("1734567890.12345_1.host,U=4242:2,FS")
	if key != "1734567890.12345_1.host,U=4242" || flags != "FS" || uid != 4242 {
		t.Errorf("got %q %q %d", key, flags, uid)
	}
	key, flags, uid = ParseFilename("1734567890.M1P2.host")
	if key != "1734567890.M1P2.host" || flags != "" || uid != 0 {
		t.Errorf("got %q %q %d", key, flags, uid)
	}
}

func TestListFolders(t *testing.T) {
	root := t.TempDir()
	mk := func(p string) {
		for _, s := range []string{"cur", "new", "tmp"} {
			if err := os.MkdirAll(filepath.Join(root, p, s), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("INBOX")
	mk("Magazine")
	mk("Magazine/Sexy")
	mk("&MLQw33ux-")
	mk("Sent Messages")
	os.WriteFile(filepath.Join(root, "INBOX", "cur", "1.a,U=1:2,S"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "INBOX", "new", "2.b,U=2"), []byte("x"), 0o644)

	fs, err := ListFolders(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range fs {
		got[f.Path] = f.Name
	}
	want := map[string]string{"INBOX": "INBOX", "Magazine": "Magazine", "Magazine/Sexy": "Magazine/Sexy",
		"&MLQw33ux-": "ゴミ箱", "Sent Messages": "Sent Messages"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("folder %q: got name %q, want %q", k, got[k], v)
		}
	}
	if fs[0].Path != "INBOX" {
		t.Errorf("INBOX should be first: %v", fs[0])
	}
	ents, err := List(root, fs[0])
	if err != nil || len(ents) != 2 {
		t.Fatalf("List: %v %v", ents, err)
	}
	if !ents[0].Seen() || ents[1].Seen() || ents[1].UID != 2 {
		t.Errorf("entries: %+v", ents)
	}
}
