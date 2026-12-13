package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	colorMuted  = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#9CA3AF"}
	colorAccent = lipgloss.AdaptiveColor{Light: "#2563EB", Dark: "#60A5FA"}
	colorGreen  = lipgloss.AdaptiveColor{Light: "#16A34A", Dark: "#4ADE80"}
	colorYellow = lipgloss.AdaptiveColor{Light: "#CA8A04", Dark: "#FACC15"}
	colorRed    = lipgloss.AdaptiveColor{Light: "#DC2626", Dark: "#F87171"}
	colorBorder = lipgloss.AdaptiveColor{Light: "#D1D5DB", Dark: "#374151"}

	brandStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	mutedStyle = lipgloss.NewStyle().
			Foreground(colorMuted)

	headerBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1)

	bodyBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(1, 1)

	activeTabStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent).
			Border(lipgloss.NormalBorder(), false, false, true, false).
			BorderForeground(colorAccent).
			Padding(0, 1)

	inactiveTabStyle = lipgloss.NewStyle().
				Foreground(colorMuted).
				Padding(0, 1)

	bannerErrStyle = lipgloss.NewStyle().
			Foreground(colorRed).
			Bold(true)

	noticeStyle = lipgloss.NewStyle().
			Foreground(colorAccent)

	tableHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorMuted)
)

// View renders the complete Kura dashboard.
func (m Model) View() string {
	width := m.width
	if width <= 0 {
		width = 100
	}
	innerWidth := max(width-4, 40)

	var sections []string
	sections = append(sections, m.renderHeader(innerWidth))
	if !m.connected && m.connErr != "" {
		sections = append(sections, bannerErrStyle.Render("OFFLINE: "+m.connErr+" (reconnecting...)"))
	}
	sections = append(sections, m.renderTabs())
	sections = append(sections, bodyBoxStyle.Width(innerWidth).Render(m.renderBody(innerWidth-2)))
	sections = append(sections, m.renderFooter())

	return strings.Join(sections, "\n")
}

func (m Model) renderHeader(width int) string {
	stateStr := m.status.State
	if stateStr == "" {
		stateStr = "disconnected"
	}
	badge := stateBadge(stateStr)

	left := brandStyle.Render("KURA") + "  " + badge
	stats := fmt.Sprintf(
		"Files: %d  |  Size: %s  |  Uploads: %d  |  Retries: %d",
		m.status.TotalFiles,
		formatBytes(m.status.TotalBytes),
		m.status.ActiveUploads,
		m.status.QueuedRetries,
	)
	line := left + "    " + mutedStyle.Render(stats)
	return headerBoxStyle.Width(width).Render(line)
}

func (m Model) renderTabs() string {
	labels := []struct {
		tab   Tab
		label string
	}{
		{TabUploads, "1 Uploads"},
		{TabTargets, "2 Targets"},
		{TabRetries, "3 Retries / Errors"},
		{TabActivity, "4 Activity"},
	}

	parts := make([]string, 0, len(labels))
	for _, item := range labels {
		if m.activeTab == item.tab {
			parts = append(parts, activeTabStyle.Render(item.label))
		} else {
			parts = append(parts, inactiveTabStyle.Render(item.label))
		}
	}
	return strings.Join(parts, "  ")
}

func (m Model) renderBody(width int) string {
	switch m.activeTab {
	case TabUploads:
		return m.renderUploads(width)
	case TabTargets:
		return m.renderTargets()
	case TabRetries:
		return m.renderRetries()
	case TabActivity:
		return m.renderActivity()
	default:
		return ""
	}
}

func (m Model) renderUploads(width int) string {
	if len(m.active) == 0 {
		return mutedStyle.Render("No active uploads.")
	}

	var b strings.Builder
	for i, u := range m.active {
		if i > 0 {
			b.WriteByte('\n')
		}
		pct := u.Percent
		if pct == 0 && u.TotalBytes > 0 {
			pct = float64(u.BytesTransferred) * 100 / float64(u.TotalBytes)
		}
		ratio := pct / 100.0
		if ratio < 0 {
			ratio = 0
		} else if ratio > 1 {
			ratio = 1
		}

		const nameColWidth = 36
		name := truncate(fmt.Sprintf("%s/%s", u.Target, u.RelPath), nameColWidth)
		bar := m.progress.ViewAs(ratio)
		meta := fmt.Sprintf(
			"%s / %s  (%s)",
			formatBytes(u.BytesTransferred),
			formatBytes(u.TotalBytes),
			formatSpeed(u.SpeedBps),
		)
		fmt.Fprintf(&b, "%-*s  %s  %s", nameColWidth, name, bar, mutedStyle.Render(meta))
	}
	return b.String()
}

func (m Model) renderTargets() string {
	if len(m.targets) == 0 {
		return mutedStyle.Render("No configured targets.")
	}

	var b strings.Builder
	b.WriteString(tableHeaderStyle.Render(fmt.Sprintf(
		"%-14s %-22s %-16s %-10s %8s %10s %-16s %s",
		"NAME", "LOCAL PATH", "BUCKET", "STATE", "FILES", "SIZE", "LAST SYNC", "LAST ERROR",
	)))
	for _, tgt := range m.targets {
		b.WriteByte('\n')
		lastSync := "-"
		if tgt.LastSyncAt != nil {
			lastSync = tgt.LastSyncAt.Local().Format("2006-01-02 15:04")
		}
		errStr := tgt.LastError
		if errStr == "" {
			errStr = "-"
		}
		fmt.Fprintf(&b,
			"%-14s %-22s %-16s %-10s %8d %10s %-16s %s",
			truncate(tgt.Name, 14),
			truncate(tgt.LocalPath, 22),
			truncate(tgt.Bucket, 16),
			truncate(tgt.State, 10),
			tgt.FileCount,
			formatBytes(tgt.TotalBytes),
			lastSync,
			truncate(errStr, 30),
		)
	}
	return b.String()
}

func (m Model) renderRetries() string {
	if len(m.retries) == 0 {
		return mutedStyle.Render("No queued retries.")
	}

	var b strings.Builder
	b.WriteString(tableHeaderStyle.Render(fmt.Sprintf(
		"%-14s %-26s %-8s %8s %-16s %s",
		"TARGET", "PATH", "OP", "ATTEMPTS", "NEXT RETRY", "LAST ERROR",
	)))
	for _, r := range m.retries {
		b.WriteByte('\n')
		next := "-"
		if !r.NextRetryAt.IsZero() {
			next = r.NextRetryAt.Local().Format("15:04:05")
		}
		fmt.Fprintf(&b,
			"%-14s %-26s %-8s %8d %-16s %s",
			truncate(r.Target, 14),
			truncate(r.RelPath, 26),
			truncate(r.Op, 8),
			r.Attempts,
			next,
			truncate(r.LastError, 36),
		)
	}
	return b.String()
}

func (m Model) renderActivity() string {
	if len(m.recent) == 0 {
		return mutedStyle.Render("No recent activity.")
	}

	var b strings.Builder
	b.WriteString(tableHeaderStyle.Render(fmt.Sprintf(
		"%-10s %-10s %-14s %-26s %-8s %10s %s",
		"TIME", "STATUS", "TARGET", "PATH", "OP", "SIZE", "ERROR",
	)))
	limit := min(len(m.recent), 20)
	for _, a := range m.recent[:limit] {
		b.WriteByte('\n')
		ts := "-"
		if !a.CreatedAt.IsZero() {
			ts = a.CreatedAt.Local().Format("15:04:05")
		}
		errStr := a.Error
		if errStr == "" {
			errStr = "-"
		}
		fmt.Fprintf(&b,
			"%-10s %s %-14s %-26s %-8s %10s %s",
			ts,
			formatActivityStatus(a.Status),
			truncate(a.Target, 14),
			truncate(a.RelPath, 26),
			truncate(a.Op, 8),
			formatBytes(a.Size),
			truncate(errStr, 30),
		)
	}
	return b.String()
}

func (m Model) renderFooter() string {
	pauseHint := "p: pause"
	if m.status.Paused {
		pauseHint = "p: resume"
	}
	hints := mutedStyle.Render(fmt.Sprintf(
		"tab/1-4: switch tabs  •  %s  •  s: sync  •  r: flush retries  •  q: quit",
		pauseHint,
	))
	if m.notice != "" {
		return hints + "   " + noticeStyle.Render("["+m.notice+"]")
	}
	return hints
}

func stateBadge(state string) string {
	style := lipgloss.NewStyle().Bold(true)
	switch state {
	case "idle":
		style = style.Foreground(colorGreen)
	case "syncing":
		style = style.Foreground(colorAccent)
	case "paused":
		style = style.Foreground(colorYellow)
	case "error", "disconnected":
		style = style.Foreground(colorRed)
	default:
		style = style.Foreground(colorMuted)
	}
	return style.Render("[" + strings.ToUpper(state) + "]")
}

func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KB", "MB", "GB", "TB", "PB"}
	if exp >= len(suffixes) {
		exp = len(suffixes) - 1
	}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), suffixes[exp])
}

func formatSpeed(bps int64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	if bps >= 1024*1024 {
		return fmt.Sprintf("%.1f MB/s", float64(bps)/(1024*1024))
	}
	if bps >= 1024 {
		return fmt.Sprintf("%.1f KB/s", float64(bps)/1024)
	}
	return fmt.Sprintf("%d B/s", bps)
}

func formatActivityStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "completed":
		return lipgloss.NewStyle().Foreground(colorGreen).Render(fmt.Sprintf("%-10s", "completed"))
	case "error", "failed":
		return lipgloss.NewStyle().Foreground(colorRed).Render(fmt.Sprintf("%-10s", "failed"))
	default:
		if status == "" {
			status = "-"
		}
		return mutedStyle.Render(fmt.Sprintf("%-10s", truncate(status, 10)))
	}
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}
