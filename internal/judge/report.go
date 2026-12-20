package judge

import (
	"fmt"
	"io"
	"math"
	"sort"
	"text/tabwriter"
)

// Thresholds は振り分けのしきい値（SPEC 14章：0.6 以上は Learning.Spam、0.5 以上は Junk-prob）。
type Thresholds struct {
	Spam float64
	Prob float64
}

// DefaultThresholds は現状の procmail の値。
var DefaultThresholds = Thresholds{Spam: 0.6, Prob: 0.5}

// Bucket は確率から振り分け先を決める。
func (t Thresholds) Bucket(p float64) string {
	switch {
	case p >= t.Spam:
		return "Learning.Spam"
	case p >= t.Prob:
		return "Junk-prob"
	default:
		return "INBOX"
	}
}

// Report はシャドーモードの突き合わせの結果。
type Report struct {
	Total, Done, Errors, Skipped int
	Compared, Agree              int
	Matrix                       map[[2]string]int // [Unbox の振り分け先, VPS の振り分け先] → 件数
	Disagreements                []Verdict
	MaxDiff                      float64
}

// MakeReport は判定の記録を集計する。
func MakeReport(vs []Verdict, th Thresholds) *Report {
	r := &Report{Matrix: map[[2]string]int{}}
	for _, v := range vs {
		r.Total++
		switch v.Status {
		case StatusDone:
			r.Done++
		case StatusSkipped:
			r.Skipped++
			continue
		default:
			r.Errors++
			continue
		}
		if v.Probability == nil || v.VPSProbability == nil {
			continue
		}
		r.Compared++
		ours, theirs := th.Bucket(*v.Probability), th.Bucket(*v.VPSProbability)
		r.Matrix[[2]string{ours, theirs}]++
		if ours == theirs {
			r.Agree++
		} else {
			r.Disagreements = append(r.Disagreements, v)
		}
		r.MaxDiff = math.Max(r.MaxDiff, math.Abs(*v.Probability-*v.VPSProbability))
	}
	return r
}

// Print は結果を表示する。
func (r *Report) Print(w io.Writer, th Thresholds) {
	fmt.Fprintf(w, "判定 %d件（完了 %d / 失敗 %d / 対象外 %d）\n", r.Total, r.Done, r.Errors, r.Skipped)
	if r.Compared == 0 {
		fmt.Fprintln(w, "VPS 側の結果（X-Spam-Probability）と比べられたものはまだありません。")
		return
	}
	fmt.Fprintf(w, "VPS 側と比べた %d件のうち、振り分け先が一致 %d件（%.1f%%）。確率の差の最大 %.2f\n\n",
		r.Compared, r.Agree, 100*float64(r.Agree)/float64(r.Compared), r.MaxDiff)
	buckets := []string{"INBOX", "Junk-prob", "Learning.Spam"}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprint(tw, "Unbox＼VPS\t")
	for _, b := range buckets {
		fmt.Fprint(tw, b+"\t")
	}
	fmt.Fprintln(tw)
	for _, a := range buckets {
		fmt.Fprint(tw, a+"\t")
		for _, b := range buckets {
			fmt.Fprintf(tw, "%d\t", r.Matrix[[2]string{a, b}])
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	if len(r.Disagreements) == 0 {
		return
	}
	sort.Slice(r.Disagreements, func(i, j int) bool { return r.Disagreements[i].JudgedAt.After(r.Disagreements[j].JudgedAt) })
	fmt.Fprintln(w, "\n振り分け先が違ったもの（新しい順、最大20件）:")
	for i, v := range r.Disagreements {
		if i >= 20 {
			break
		}
		fmt.Fprintf(w, "  %s  %s  Unbox %.2f / VPS %.2f  %s\n", v.JudgedAt.Format("01-02 15:04"), v.MessageID,
			*v.Probability, *v.VPSProbability, v.Reason)
	}
}
