package inject

// 보관의 알림 줄: 하루 정리가 오래된 기록을 지우기 전에(memory/retention.go) 세션 시작이 무엇을 언제부터 지우는지와 남기는 법을
// 한 줄로 알린다. 묶음은 사람의 화면이 아니라 AI의 문맥에 들어가므로, 줄은 사용자에게 전해 달라는 말로 시작한다. 하루 한 번, 서로 다른 사흘에 나온다. 줄이 정말 실린 묶음만 알린 것으로 센다: 센 것이 지워도 된다는 근거이므로,
// 쓰기가 실패하면 세지 않은 채로 두고 다음에 다시 알린다.
//
// 글은 정리의 줄(learn.go)처럼 i18n에서 읽어 사람의 언어를 따르고, 회상 설정과 따로 돈다.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// retentionNotice is what a session start's retention line keeps once the bundle is settled.
type retentionNotice struct {
	line  string // "" = 줄이 없다
	kinds []string
}

// retentionLines puts the retention line, when there is something to tell today, after lines and keeps what it told
// in told. It only reads one meta value; a read that fails gives no line, and then nothing is removed either.
func retentionLines(s *memory.Store, cfg config.Config, lines []string, told *noticeTold) []string {
	kinds, err := s.RetentionToTell(cfg.HistoryDays, cfg.SnapshotKeep)
	if err != nil || len(kinds) == 0 {
		return lines
	}
	told.retention.line = retentionLine(kinds, cfg.HistoryDays)
	for _, k := range kinds {
		told.retention.kinds = append(told.retention.kinds, k.Kind)
	}
	return append(lines, told.retention.line)
}

// keep counts the telling when the bundle's text holds the line.
func (n retentionNotice) keep(s *memory.Store, text string) {
	if n.line != "" && strings.Contains(text, n.line) {
		_ = s.RetentionTold(n.kinds)
	}
}

// retentionLine is the line that asks the AI to tell the user of kinds: from which day each is removed, how many there are and the settings
// that keep them. "" when there are none.
func retentionLine(kinds []memory.RetentionStatus, historyDays int) string {
	if len(kinds) == 0 {
		return ""
	}
	byDay := map[string][]string{}
	var days, keep []string
	for _, k := range kinds {
		if byDay[k.From] == nil {
			days = append(days, k.From)
		}
		byDay[k.From] = append(byDay[k.From], RetentionItem(k.Kind, k.Waiting, k.Bytes, historyDays))
		setting := "orbit-mem config set historyDays 0"
		if k.Kind == memory.RetainSnapshots {
			setting = "orbit-mem config set snapshotKeep 0"
		}
		if !slices.Contains(keep, setting) {
			keep = append(keep, setting)
		}
	}
	slices.Sort(days)
	parts := make([]string, len(days))
	for i, day := range days {
		parts[i] = i18n.T("retention.from", RetentionDay(day), strings.Join(byDay[day], " · "))
	}
	return i18n.T("retention.notice", strings.Join(parts, ", "), strings.Join(keep, ", "))
}

// RetentionItem names n old records of kind for a person. historyDays is the setting, bytes the size of the copies.
func RetentionItem(kind string, n int, bytes int64, historyDays int) string {
	switch kind {
	case memory.RetainInject:
		return i18n.T("retention.item.inject", historyDays, memory.CountText(n))
	case memory.RetainMarks:
		return i18n.T("retention.item.marks", historyDays, memory.CountText(n))
	}
	mb := float64(bytes) / (1 << 20)
	size := fmt.Sprintf("%.1fMB", mb)
	if mb >= 10 {
		size = fmt.Sprintf("%.0fMB", mb)
	}
	return i18n.T("retention.item.snapshots", memory.CountText(n), size)
}

// RetentionDay is a day (YYYY-MM-DD) as the retention texts say it, without the year.
func RetentionDay(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	if i18n.Current() == i18n.KO {
		return fmt.Sprintf("%d월 %d일", t.Month(), t.Day())
	}
	return t.Format("January 2")
}
