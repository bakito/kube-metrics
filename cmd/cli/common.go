package cli

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/v2/canvas/runes"
	"github.com/NimbleMarkets/ntcharts/v2/linechart/streamlinechart"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"golang.org/x/text/message"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const (
	warnPercent = 70
	critPercent = 90

	noValue = "–"

	dsLimit   = "a-limit"
	dsRequest = "b-request"
	dsUsage   = "c-usage"
)

// Only the 16 base ANSI colors are used, so the UI follows the terminal theme (light and dark).
// Text uses the default foreground; secondary text is rendered faint instead of a fixed gray.
var (
	colorOK     = lipgloss.Color("2")
	colorWarn   = lipgloss.Color("3")
	colorCrit   = lipgloss.Color("1")
	colorAccent = lipgloss.Color("6")
	colorMem    = lipgloss.Color("4")
	colorMuted  = lipgloss.Color("8")

	dimStyle     = lipgloss.NewStyle().Faint(true)
	boldStyle    = lipgloss.NewStyle().Bold(true)
	accentStyle  = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	warnStyle    = lipgloss.NewStyle().Foreground(colorWarn)
	critStyle    = lipgloss.NewStyle().Foreground(colorCrit).Bold(true)
	mutedStyle   = lipgloss.NewStyle().Foreground(colorMuted)
	cpuStyle     = lipgloss.NewStyle().Foreground(colorOK)
	memStyle     = lipgloss.NewStyle().Foreground(colorMem)
	limitStyle   = lipgloss.NewStyle().Foreground(colorCrit).Faint(true)
	requestStyle = lipgloss.NewStyle().Foreground(colorWarn).Faint(true)

	errorStyle = lipgloss.NewStyle().
			Foreground(colorCrit).
			Bold(true).
			Padding(1, 2).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorCrit)

	optionStyle = lipgloss.NewStyle().Foreground(colorAccent).Italic(true)
)

type tickMsg time.Time

// resolveError is a startup error that optionally carries valid alternatives.
type resolveError struct {
	err     error
	options []string
}

func (e *resolveError) Error() string {
	if len(e.options) == 0 {
		return e.err.Error()
	}
	return fmt.Sprintf("%v\navailable options:\n  %s", e.err, strings.Join(e.options, "\n  "))
}

func (e *resolveError) Unwrap() error { return e.err }

// errorModel shows a startup error full screen, so it stays readable when started as k9s plugin.
type errorModel struct {
	err     error
	options []string
	height  int
}

func (errorModel) Init() tea.Cmd { return nil }

func (m errorModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.height = msg.Height
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "enter", "ctrl+c":
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m errorModel) View() tea.View {
	var sb strings.Builder
	sb.WriteString(errorStyle.Render(fmt.Sprintf("Error: %v", m.err)))

	if len(m.options) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString(boldStyle.Render("Available options:"))
		sb.WriteString("\n")
		maxOpts := len(m.options)
		if m.height > 0 {
			maxOpts = min(maxOpts, max(1, m.height-lipgloss.Height(sb.String())-3))
		}
		for _, opt := range m.options[:maxOpts] {
			fmt.Fprintf(&sb, "  - %s\n", optionStyle.Render(opt))
		}
		if maxOpts < len(m.options) {
			sb.WriteString(dimStyle.Render(fmt.Sprintf("  … and %d more", len(m.options)-maxOpts)) + "\n")
		}
	}

	sb.WriteString("\n" + dimStyle.Render("Press q to quit"))

	v := tea.NewView(sb.String())
	v.AltScreen = true
	return v
}

// showError displays the error full screen when attached to a terminal, otherwise the error is returned.
func showError(err error) error {
	if !isTerminal() {
		return err
	}
	m := errorModel{err: err}
	if re, ok := errors.AsType[*resolveError](err); ok {
		m.err = re.err
		m.options = re.options
	}
	_, runErr := tea.NewProgram(m).Run()
	return runErr
}

func isTerminal() bool {
	return term.IsTerminal(os.Stdout.Fd()) && term.IsTerminal(os.Stdin.Fd())
}

func isNotFound(err error) bool {
	return apierrors.IsNotFound(err)
}

// milliCoresBelow is the reference value up to which cpu is shown in millicores instead of cores.
const milliCoresBelow = 10

// formatCPU formats cores; the unit is selected by ref, so related values share a unit.
func formatCPU(p *message.Printer, v, ref float64) string {
	if ref < milliCoresBelow {
		return p.Sprintf("%.0fm", v*1000)
	}
	return p.Sprintf("%.2f", v)
}

// formatMem formats Mi; the unit is selected by ref, so related values share a unit.
func formatMem(p *message.Printer, v, ref float64) string {
	if ref < 1024 {
		return p.Sprintf("%.0fMi", v)
	}
	return p.Sprintf("%.2fGi", v/1024)
}

type valueFormat func(p *message.Printer, v, ref float64) string

// cpuFactor and memFactor convert a value to the unit used by the format for ref.
func cpuFactor(ref float64) float64 {
	if ref < milliCoresBelow {
		return 1000
	}
	return 1
}

func memFactor(ref float64) float64 {
	if ref < 1024 {
		return 1
	}
	return 1.0 / 1024
}

func percentOf(v, capacity float64) (float64, bool) {
	if capacity <= 0 {
		return 0, false
	}
	return v / capacity * 100, true
}

// usageStyle returns the color for a usage percentage.
func usageStyle(percent float64) lipgloss.Style {
	switch {
	case percent >= critPercent:
		return lipgloss.NewStyle().Foreground(colorCrit)
	case percent >= warnPercent:
		return lipgloss.NewStyle().Foreground(colorWarn)
	default:
		return lipgloss.NewStyle().Foreground(colorOK)
	}
}

// bar renders a usage bar of the given width.
func bar(percent float64, width int) string {
	if width <= 0 {
		return ""
	}
	filled := int(math.Round(percent / 100 * float64(width)))
	filled = max(0, min(width, filled))
	if percent > 0 && filled == 0 {
		filled = 1
	}
	return usageStyle(percent).Render(strings.Repeat("█", filled)) +
		dimStyle.Render(strings.Repeat("░", width-filled))
}

// fit truncates or pads s to exactly width cells.
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	w := lipgloss.Width(s)
	if w > width {
		s = ansi.Truncate(s, width, "…")
		w = lipgloss.Width(s)
	}
	if w < width {
		s += strings.Repeat(" ", width-w)
	}
	return s
}

// fitBlock makes the content exactly width x height cells.
func fitBlock(content string, width, height int) string {
	if height <= 0 {
		return ""
	}
	lines := strings.Split(content, "\n")
	out := make([]string, height)
	for i := range out {
		if i < len(lines) {
			out[i] = fit(lines[i], width)
		} else {
			out[i] = strings.Repeat(" ", max(0, width))
		}
	}
	return strings.Join(out, "\n")
}

// spread places left and right on one line of the given width.
func spread(left, right string, width int) string {
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return fit(left, width)
	}
	return left + strings.Repeat(" ", gap) + right
}

// titledBox renders content in a box of exactly width x height cells with the title in the top border.
func titledBox(title, content string, width, height int, selected bool) string {
	if width < 4 || height < 2 {
		return fitBlock(content, width, height)
	}
	border := lipgloss.RoundedBorder()
	style := mutedStyle
	if selected {
		border = lipgloss.ThickBorder()
		style = accentStyle
	}

	inner := width - 2
	top := style.Render(border.TopLeft + border.Top)
	used := 1
	if title != "" && inner > 6 {
		t := ansi.Truncate(title, inner-4, "…")
		top += " " + t + " "
		used += lipgloss.Width(t) + 2
	}
	top += style.Render(strings.Repeat(border.Top, max(0, inner-used)) + border.TopRight)

	lines := make([]string, 0, height)
	lines = append(lines, top)
	side := style.Render(border.Left)
	for l := range strings.SplitSeq(fitBlock(content, inner, height-2), "\n") {
		lines = append(lines, side+l+style.Render(border.Right))
	}
	lines = append(lines, style.Render(border.BottomLeft+strings.Repeat(border.Bottom, inner)+border.BottomRight))
	return strings.Join(lines, "\n")
}

type chartOptions struct {
	width, height int
	values        []float64
	capacity      float64 // 0: none
	request       float64 // 0: none
	fitData       bool    // scale to the data instead of the capacity
	minRange      float64 // the smallest y range
	style         lipgloss.Style
	format        valueFormat
	factor        func(ref float64) float64
	printer       *message.Printer
}

// renderChart draws the values as a line chart, the newest value is on the right.
// It returns the chart, the number of visible values and whether limit and request lines were drawn.
func renderChart(o chartOptions) (view string, visible int, withLimit, withRequest bool) {
	if o.width < 12 || o.height < 2 {
		return fitBlock("", o.width, o.height), 0, false, false
	}

	values := o.values
	if len(values) > o.width {
		values = values[len(values)-o.width:]
	}
	maxY := o.minRange
	for _, v := range values {
		maxY = math.Max(maxY, v*1.1)
	}
	if !o.fitData && o.capacity > 0 {
		// keep some headroom, so the limit line is not drawn on the upper edge
		maxY = math.Max(maxY, o.capacity*1.05)
	}

	c := streamlinechart.New(o.width, o.height)
	c.AutoMinY = false
	c.AutoMaxY = false
	c.AxisStyle = mutedStyle
	c.LabelStyle = dimStyle
	// the chart uses the displayed unit, so the ticks are round numbers
	factor := o.factor(maxY)
	c.YLabelFormatter = func(_ int, v float64) string {
		return o.format(o.printer, v/factor, maxY)
	}
	c.SetYStep(max(1, min(4, o.height/3)))
	c.SetNiceTicks(false, true)
	c.SetNiceYRange(0, maxY*factor)
	c.SetDataSetStyles(dsLimit, runes.ThinLineStyle, limitStyle)
	c.SetDataSetStyles(dsRequest, runes.ThinLineStyle, requestStyle)
	c.SetDataSetStyles(dsUsage, runes.ArcLineStyle, o.style)

	graphWidth := c.GraphWidth() + 1
	if len(values) > graphWidth {
		values = values[len(values)-graphWidth:]
	}
	withLimit = o.capacity > 0 && o.capacity <= maxY
	withRequest = o.request > 0 && o.request <= maxY
	for range graphWidth {
		if withLimit {
			c.PushDataSet(dsLimit, o.capacity*factor)
		}
		if withRequest {
			c.PushDataSet(dsRequest, o.request*factor)
		}
	}
	for _, v := range values {
		c.PushDataSet(dsUsage, v*factor)
	}
	c.DrawAll()
	return fitBlock(c.View(), o.width, o.height), len(values), withLimit, withRequest
}

// formatAge renders a duration compact, e.g. 45s, 2m30s, 1h05m.
func formatAge(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}
