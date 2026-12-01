package pricing

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Beijing 固定 UTC+8，不跟随系统时区：峰谷规则以北京时间为准，
// 换一台在 UTC 的机器不该把"高峰"算错。
var Beijing = time.FixedZone("CST", 8*60*60)

// 高峰窗口，左闭右开（小时）。
var windows = [][2]int{{9, 12}, {14, 18}}

// Reason 说明当前为什么是高峰或空闲，用于文案与排查。
type Reason string

const (
	ReasonInPeak  Reason = "in-peak"  // 落在 09-12 / 14-18
	ReasonOffPeak Reason = "off-peak" // 工作日但不在窗口内（午休、夜间）
	ReasonWeekend Reason = "weekend"  // 周六、周日
	ReasonHoliday Reason = "holiday"  // 法定节假日
)

// Window 是一次时段判定的完整结果。宁可用结构体一次算全，也不要调用方自己拼。
type Window struct {
	Now      time.Time // 判定所用的时刻（已转到北京时间）
	Peak     bool      // 当前是否高峰
	Reason   Reason    // 为什么
	Next     time.Time // 下一次时段切换时刻（北京时间）
	NextPeak bool      // 切换之后是高峰还是空闲
	Assumed  bool      // 当年节假日表缺失，按"非法定节假日"处理（可能高估）
}

// Holidays 是按年存放的中国法定节假日表。
type Holidays struct {
	Source     string              `json:"source"`
	VerifiedAt string              `json:"verified_at"`
	Note       string              `json:"note,omitempty"`
	Years      map[string][]string `json:"years"`

	set   map[string]bool
	known map[int]bool
}

var (
	holidaysOnce sync.Once
	holidaysDef  *Holidays
)

// HolidaysDefault 返回内嵌节假日表。
func HolidaysDefault() *Holidays {
	holidaysOnce.Do(func() {
		b, err := assets.ReadFile("holidays_cn.json")
		if err != nil {
			panic("pricing: 读取内嵌节假日失败: " + err.Error())
		}
		h, err := HolidaysFromJSON(b)
		if err != nil {
			panic("pricing: 内嵌节假日损坏: " + err.Error())
		}
		holidaysDef = h
	})
	return holidaysDef
}

// HolidaysFromJSON 解析节假日表（测试与 ~/.tokenwatch/holidays.json 覆盖用）。
func HolidaysFromJSON(data []byte) (*Holidays, error) {
	var h Holidays
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("解析节假日表: %w", err)
	}
	if len(h.Years) == 0 {
		return nil, fmt.Errorf("节假日表为空")
	}

	h.set = make(map[string]bool)
	h.known = make(map[int]bool)
	for year, dates := range h.Years {
		y, err := strconv.Atoi(year)
		if err != nil {
			return nil, fmt.Errorf("节假日表的年份 %q 不是数字", year)
		}
		for _, d := range dates {
			t, perr := time.Parse("2006-01-02", d)
			if perr != nil {
				return nil, fmt.Errorf("节假日 %q 不是 YYYY-MM-DD: %w", d, perr)
			}
			if t.Year() != y {
				return nil, fmt.Errorf("节假日 %q 与所属年份 %s 不一致", d, year)
			}
			h.set[t.Format("2006-01-02")] = true
		}
		h.known[y] = true
	}
	return &h, nil
}

// IsHoliday 判断某个时刻落在法定节假日当天（按北京时间取日期）。
func (h *Holidays) IsHoliday(t time.Time) bool {
	return h.set[t.In(Beijing).Format("2006-01-02")]
}

// CoversYear 表示该年是否有节假日数据。缺失时需要上层提示"可能高估"。
func (h *Holidays) CoversYear(year int) bool {
	return h.known[year]
}

// CoveredYears 返回已收录的年份（升序）。
func (h *Holidays) CoveredYears() []int {
	years := make([]int, 0, len(h.known))
	for y := range h.known {
		years = append(years, y)
	}
	sort.Ints(years)
	return years
}

// At 是唯一的时段真相：先用一次判定给出当前状态与下一次切换。
func At(t time.Time, h *Holidays) Window {
	bj := t.In(Beijing)
	if h == nil {
		h = HolidaysDefault()
	}

	w := Window{
		Now:     bj,
		Peak:    peakAt(bj, h),
		Assumed: !h.CoversYear(bj.Year()),
		Reason:  reasonOf(bj, h),
	}
	w.Next = nextSwitch(bj, h)
	w.NextPeak = peakAt(w.Next, h)
	return w
}

// IsPeak 是 At 的简化版，便于测试与内部调用。
func IsPeak(t time.Time, h *Holidays) bool {
	return peakAt(t, h)
}

// UntilSwitch 返回距离下一次时段切换的时长（可能为 0，理论上不会为负）。
func UntilSwitch(t time.Time, h *Holidays) time.Duration {
	d := nextSwitch(t, h).Sub(t.In(Beijing))
	if d < 0 {
		return 0
	}
	return d
}

func peakAt(t time.Time, h *Holidays) bool {
	if !isWorkday(t, h) {
		return false
	}
	return inWindow(t.In(Beijing).Hour())
}

func reasonOf(t time.Time, h *Holidays) Reason {
	wd := t.In(Beijing).Weekday()
	switch {
	case wd == time.Saturday || wd == time.Sunday:
		return ReasonWeekend
	case h.IsHoliday(t):
		return ReasonHoliday
	case inWindow(t.In(Beijing).Hour()):
		return ReasonInPeak
	default:
		return ReasonOffPeak
	}
}

func inWindow(hour int) bool {
	for _, w := range windows {
		if hour >= w[0] && hour < w[1] {
			return true
		}
	}
	return false
}

func isWorkday(t time.Time, h *Holidays) bool {
	bj := t.In(Beijing)
	if bj.Weekday() == time.Saturday || bj.Weekday() == time.Sunday {
		return false
	}
	return !h.IsHoliday(bj)
}

// nextSwitch 返回下一次 09:00 / 12:00 / 14:00 / 18:00 中最近的一个未来时刻；
// 当天用尽则跳到下一个工作日 09:00（跳过周末与节假日）。
func nextSwitch(t time.Time, h *Holidays) time.Time {
	bj := t.In(Beijing)
	day0 := time.Date(bj.Year(), bj.Month(), bj.Day(), 0, 0, 0, 0, Beijing)

	for i := 0; i <= 7; i++ {
		d := day0.AddDate(0, 0, i)
		if !isWorkday(d, h) {
			continue
		}
		for _, w := range windows {
			for _, hour := range []int{w[0], w[1]} {
				c := time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, Beijing)
				if c.After(bj) {
					return c
				}
			}
		}
	}
	return bj.Add(24 * time.Hour)
}
