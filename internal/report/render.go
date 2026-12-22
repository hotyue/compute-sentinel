package report

import (
	"fmt"
	"strings"
)

// Render 把日报渲染为 Telegram 消息正文（纯文本；配合 Message.Pre 的 <pre>
// 等宽渲染，柱状图对齐）。多卡已聚合为节点级，每小时一根柱。
func Render(rep *DayReport) string {
	var b strings.Builder

	// 概览：按显示宽度贪心装行（手机竖屏 <pre> 约 34 列），
	// 放得下的字段尽量放，放不下整字段换行，绝不把单个字段折成两行。
	fields := []string{
		fmt.Sprintf("有效利用率 %.0f%%", rep.OverallEffPct),
		fmt.Sprintf("运算 %.0fm", rep.TotalBusyMin),
		fmt.Sprintf("受限 %.0fm", rep.TotalThrottleMin),
		fmt.Sprintf("运算时均 util %.0f%%", rep.BusyAvgUtil),
	}
	b.WriteString(wrapFields(fields, " | "))
	b.WriteString("\n")

	if rep.GPUCount > 0 || len(rep.GPUNames) > 0 {
		gpuFields := []string{fmt.Sprintf("GPU×%d", rep.GPUCount)}
		gpuFields = append(gpuFields, rep.GPUNames...)
		b.WriteString(wrapFields(gpuFields, " | "))
		b.WriteString("\n")
	}
	if !rep.ThrottleOK {
		b.WriteString("(无降频原因数据，受限分钟未计入)\n")
	}
	b.WriteString("\n")

	// 24 根柱：分两栏，每栏 12 根（适配手机竖屏）
	const barWidth = 8
	for row := 0; row < 12; row++ { // 每柱显示 2 行（24 行覆盖 24 柱）
		// 左栏：小时 0-11
		h := row
		if h <= 23 {
			b.WriteString(renderBar(rep.Hours[h], barWidth))
		}
		b.WriteString("    ") // 栏间距 4 格

		// 右栏：小时 12-23
		h2 := row + 12
		if h2 <= 23 {
			b.WriteString(renderBar(rep.Hours[h2], barWidth))
		}
		b.WriteString("\n")
	}

	// 图例
	b.WriteString("\n█ 有效利用率 ░ 空闲")
	if rep.ThrottleOK {
		b.WriteString("  ⚡=受限≥30m")
	}
	return b.String()
}

// wrapFields 把字段按显示宽度贪心装行：每行尽量多放字段，
// 放不下的字段整体移到下一行，绝不切断单个字段。
// 宽度按 rune 计（中文按 1 列估算，Telegram 等宽字体下 CJK 实际占 2 列，
// 这里用保守系数：CJK rune 计 2）。
func wrapFields(fields []string, sep string) string {
	const maxW = 34 // 手机竖屏 <pre> 安全列数
	sepW := runeWidth(sep)
	var lines []string
	var cur []string
	curW := 0
	for _, f := range fields {
		w := runeWidth(f)
		add := w
		if len(cur) > 0 {
			add += sepW
		}
		if len(cur) > 0 && curW+add > maxW {
			lines = append(lines, strings.Join(cur, sep))
			cur = nil
			curW = 0
			add = w
		}
		cur = append(cur, f)
		curW += add
	}
	if len(cur) > 0 {
		lines = append(lines, strings.Join(cur, sep))
	}
	return strings.Join(lines, "\n")
}

// runeWidth 估算字符串显示宽度：CJK/全角字符按 2 列，其余按 1 列。
func runeWidth(s string) int {
	w := 0
	for _, r := range s {
		if isWide(r) {
			w += 2
		} else {
			w += 1
		}
	}
	return w
}

func isWide(r rune) bool {
	// 常用 CJK 区段 + 全角标点
	return (r >= 0x4E00 && r <= 0x9FFF) || // CJK 统一表意文字
		(r >= 0x3400 && r <= 0x4DBF) || // CJK 扩展 A
		(r >= 0x3000 && r <= 0x303F) || // CJK 标点
		(r >= 0xFF00 && r <= 0xFFEF) || // 全角形式
		(r >= 0x2E80 && r <= 0x2EFF) // CJK 部首补充
}

// renderBar 单根柱：小时标签 + 柱体 + 百分比 + 受限标记，固定宽度便于对齐。
func renderBar(h HourStat, width int) string {
	if h.Samples == 0 {
		return fmt.Sprintf("%02d %s  --%%", h.Hour, strings.Repeat("·", width))
	}
	filled := int(h.EffPct/100*float64(width) + 0.5)
	if filled > width {
		filled = width
	}
	if filled < 0 {
		filled = 0
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	mark := ""
	if h.ThrottleMin >= 30 {
		mark = "⚡"
	}
	return fmt.Sprintf("%02d %s %3.0f%%%s", h.Hour, bar, h.EffPct, mark)
}