// Package eval は検索の受け入れ基準（SPEC 5章）を評価する。
//
// 基準値ファイル（TSV）の形式：
//
//	# コメント
//	field<TAB>term<TAB>expected[<TAB>note]
//
// field は body / from / to / subject / filename / any（全フィールド）。
// expected は Dovecot の全件走査で取った件数。合格は「基準件数を下回らないこと」かつ「1秒以内」。
package eval

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"unbox/internal/index"
)

// Case は1行分。
type Case struct {
	Field    string
	Term     string
	Expected int
	Note     string
}

// Outcome は1ケースの結果。
type Outcome struct {
	Case
	Got     int
	Elapsed time.Duration
	Err     error
}

// Pass は件数と時間の両方で合格か。
func (o Outcome) Pass(limit time.Duration) bool {
	return o.Err == nil && o.Got >= o.Expected && o.Elapsed <= limit
}

// ReadTSV は基準値ファイルを読む。
func ReadTSV(r io.Reader) ([]Case, error) {
	var out []Case
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		s := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(s) == "" || strings.HasPrefix(s, "#") {
			continue
		}
		cols := strings.Split(s, "\t")
		if len(cols) < 3 {
			return nil, fmt.Errorf("%d行目: タブ区切りで field, term, expected が必要です", line)
		}
		if line == 1 && strings.EqualFold(cols[0], "field") {
			continue // 見出し行
		}
		n, err := strconv.Atoi(strings.TrimSpace(cols[2]))
		if err != nil {
			return nil, fmt.Errorf("%d行目: 件数が数値ではありません: %q", line, cols[2])
		}
		c := Case{Field: strings.ToLower(strings.TrimSpace(cols[0])), Term: cols[1], Expected: n}
		if len(cols) > 3 {
			c.Note = cols[3]
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

// QueryFor は評価ケースを検索文字列にする。語は引用符でくくって1語として扱う。
func QueryFor(c Case) string {
	term := `"` + strings.ReplaceAll(c.Term, `"`, "") + `"`
	switch c.Field {
	case "", "any", "text", "all":
		return term
	default:
		return c.Field + ":" + term
	}
}

// Run は全ケースを検索する。各ケースは warm 回数だけ事前に実行してから測る（0 なら測るだけ）。
func Run(ctx context.Context, db *index.DB, cases []Case, exclude []string, warm int) []Outcome {
	var out []Outcome
	for _, c := range cases {
		q := QueryFor(c)
		opt := index.SearchOptions{CountOnly: true, DefaultExclude: exclude}
		for i := 0; i < warm; i++ {
			db.SearchString(ctx, q, opt)
		}
		start := time.Now()
		res, err := db.SearchString(ctx, q, opt)
		o := Outcome{Case: c, Elapsed: time.Since(start), Err: err}
		if res != nil {
			o.Got = res.Total
		}
		out = append(out, o)
	}
	return out
}

// Print は結果を表にする。不合格の数を返す。
func Print(w io.Writer, outs []Outcome, limit time.Duration) int {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "field\tterm\texpected\tgot\tdiff\tratio\ttime(ms)\tresult\t")
	fails := 0
	var total time.Duration
	for _, o := range outs {
		total += o.Elapsed
		ratio := "-"
		if o.Expected > 0 {
			ratio = fmt.Sprintf("%.0f%%", 100*float64(o.Got)/float64(o.Expected))
		}
		result := "OK"
		switch {
		case o.Err != nil:
			result = "ERROR: " + o.Err.Error()
		case o.Got < o.Expected:
			result = "FAIL(件数)"
		case o.Elapsed > limit:
			result = "FAIL(時間)"
		}
		if !o.Pass(limit) {
			fails++
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%+d\t%s\t%.0f\t%s\t\n",
			o.Field, o.Term, o.Expected, o.Got, o.Got-o.Expected, ratio, float64(o.Elapsed.Microseconds())/1000, result)
	}
	tw.Flush()
	fmt.Fprintf(w, "\n%d件中 %d件合格 / 合計 %.0fms / 上限 %v\n", len(outs), len(outs)-fails,
		float64(total.Microseconds())/1000, limit)
	return fails
}

// ReadTSVFile はファイルから読む。
func ReadTSVFile(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadTSV(f)
}
