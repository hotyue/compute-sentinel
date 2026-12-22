package report

import (
	"fmt"
	"strings"
)

// Render 把日报渲染为 Telegram 消息正文（纯文本；配合 Message.Pre 的 <pre>
// 等宽渲染，柱状图对齐）。多卡已聚合为节点级，每小时一根柱。
func Render(rep *DayReport) string {
	var b strings.Builder

	// 概览：按字段拆行，避免手机竖屏把同一字段折成两行。
	// 每行一个字段组，行内用「 | 」分隔；超长时整字段换行，不切断字段。
	fmt.Fprintf(&b, "全天有效利用率 %.0f%%\n", rep.OverallEffPct)
	fmt.Fprintf(&b, "运算 %.0fm | 受限 %.0fm\n", rep.TotalBusyMin, rep.TotalThrottleMin)
	fmt.Fprintf(&b, "运算时均 util %.0f%%\n", rep.BusyAvgUtil)

	gpuLine := ""
	if len(rep.GPUNames) > 0 {
		gpuLine = " | " + strings.Join(rep.GPUNames, " + ")
	}
	fmt.Fprintf(&b, "GPU×%d%s\n", rep.GPUCount, gpuLine)
	if !rep.ThrottleOK {
		b.WriteString("(该节点无降频原因数据，受限分钟未计入)\n")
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
