// SPDX-License-Identifier: Apache-2.0
package tooling

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

func FuzzSubtitleIntervals(f *testing.F) {
	f.Add(int64(-1), int64(200), "00:NaN")
	f.Add(int64(math.MaxInt64), int64(1), "1:1e100")
	f.Add(int64(0), int64(1000), "01:02.3")
	f.Fuzz(func(t *testing.T, start, duration int64, stamp string) {
		if ms, err := subtitleTime(stamp); err == nil && (ms < 0 || stamp == "00:NaN" || stamp == "1:1e100") {
			t.Fatal(stamp, ms)
		}
		input := fmt.Sprintf(`{"events":[{"tStartMs":%d,"dDurationMs":%d,"segs":[{"utf8":"a"}]}]}`, start, duration)
		got, err := ParseSubtitles([]byte(input))
		valid := start >= 0 && start <= math.MaxInt64-max(duration, 200)
		if (err == nil) != valid || valid && (len(got) != 1 || got[0].StartMS != start || got[0].EndMS != start+max(duration, 200)) {
			t.Fatal(got, err, input)
		}
	})
}

func FuzzMergeSubtitles(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7})
	f.Fuzz(func(t *testing.T, seq []byte) {
		if len(seq) > 256 {
			return
		}
		var input []Subtitle
		var start int64
		for _, v := range seq {
			start += int64(v)*20 + 1
			text := []string{"你好", "two words", "a!", "好。 ", "x …", "a\tb", "🌕", "三"}[v%8]
			input = append(input, Subtitle{start, start + 1000, text})
		}
		got := MergeSubtitles(slices.Clone(input))
		if !slices.Equal(got, referenceMerge(input)) {
			t.Fatal(input, got)
		}
	})
}

func BenchmarkMergeSubtitles(b *testing.B) {
	input := make([]Subtitle, 1000)
	for i := range input {
		input[i] = Subtitle{int64(i) * 500, int64(i+1) * 500, "short phrase"}
	}
	for b.Loop() {
		if len(MergeSubtitles(input)) != 67 {
			b.Fatal("wrong count")
		}
	}
}
func referenceMerge(entries []Subtitle) []Subtitle {
	var merged []Subtitle
	for _, entry := range entries {
		if len(merged) == 0 {
			merged = append(merged, entry)
			continue
		}
		last := &merged[len(merged)-1]
		runes := []rune(strings.TrimSpace(last.Text))
		punct := len(runes) > 0 && strings.ContainsRune(".!?。！？…", runes[len(runes)-1])
		if punct || len(strings.Fields(last.Text))+len(strings.Fields(entry.Text)) > 30 || entry.StartMS-last.EndMS >= 2500 {
			last.EndMS = min(last.EndMS, entry.StartMS)
			merged = append(merged, entry)
		} else {
			last.Text += " " + entry.Text
			last.EndMS = max(last.EndMS, entry.EndMS)
		}
	}
	return merged
}

func FuzzSubtitleTimeline(f *testing.F) {
	f.Add([]byte{2, 2, 4})
	f.Add([]byte{5, 1, 3})
	f.Fuzz(func(t *testing.T, seq []byte) {
		if len(seq) == 0 || len(seq) > 64 {
			return
		}
		var data strings.Builder
		for i, n := range seq {
			fmt.Fprintf(&data, "%s --> %s\n%d!\n\n", srtTime(int64(n)*100), srtTime(int64(n)*100+500), i)
		}
		cues, err := ParseSubtitles([]byte(data.String()))
		if err != nil {
			t.Fatal(err)
		}
		got := MergeSubtitles(cues)
		if len(got) != len(seq) {
			t.Fatal("lost speech", got)
		}
		indices := make([]int, len(seq))
		for i := range indices {
			indices[i] = i
		}
		slices.SortStableFunc(indices, func(i, j int) int { return int(seq[i]) - int(seq[j]) })
		for i, cue := range got {
			original := indices[i]
			if cue.Text != fmt.Sprintf("%d!", original) || cue.StartMS != int64(seq[original])*100 || cue.EndMS <= cue.StartMS || cue.EndMS > cue.StartMS+500 {
				t.Fatal(seq, got)
			}
		}
	})
}
