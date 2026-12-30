package cli

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/text/message"
)

const (
	minWidth  = 50
	minHeight = 12

	maxHistory      = 2048
	minFetchTimeout = 5 * time.Second

	sideBySideWidth  = 130 // min width to show the overview next to the details
	wideGroupWidth   = 100 // min width to show cpu and memory next to each other
	minGroupHeight   = 14  // min height of a group to show all groups stacked
	minDetailHeight  = 12  // min height of the details below the overview
	maxStackedGroups = 3
	minPaneHeight    = 8  // min height of a pane to show a chart
	minPaneWidth     = 30 // min width of a pane
)

const (
	levelOK = iota
	levelWarn
	levelCrit
)

var intervalSteps = []time.Duration{
	time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second,
	15 * time.Second, 30 * time.Second, time.Minute,
}

// series describes one monitored item: a container or a node.
type series struct {
	name   string
	cpuCap float64 // cores; limit or allocatable, 0: none
	memCap float64 // Mi; limit or allocatable, 0: none
	cpuReq float64 // cores
	memReq float64 // Mi
	status string
	level  int
}

// sample is the result of one fetch.
type sample struct {
	title  []string // breadcrumb shown in the header
	series []series
	cpu    map[string]float64 // cores by series name
	mem    map[string]float64 // Mi by series name
}

// source provides the data shown by the metricsModel. Fetch is never called concurrently.
type source interface {
	// Kind is the plural name of the series, e.g. "Containers".
	Kind() string
	// CapLabel names the capacity, e.g. "Limit".
	CapLabel() string
	// Fetch returns the current state. With an error the sample may still contain title and series.
	Fetch(ctx context.Context) (sample, error)
}

type sampleMsg struct {
	sample sample
	err    error
}

type history struct {
	t       []time.Time
	cpu     []float64
	mem     []float64
	cpuPeak float64
	memPeak float64
}

func (h *history) push(t time.Time, cpu, mem float64) {
	h.t = append(h.t, t)
	h.cpu = append(h.cpu, cpu)
	h.mem = append(h.mem, mem)
	if len(h.t) > maxHistory {
		h.t = h.t[len(h.t)-maxHistory:]
		h.cpu = h.cpu[len(h.cpu)-maxHistory:]
		h.mem = h.mem[len(h.mem)-maxHistory:]
	}
	h.cpuPeak = math.Max(h.cpuPeak, cpu)
	h.memPeak = math.Max(h.memPeak, mem)
}

func (h *history) resetPeaks() {
	h.cpuPeak, h.memPeak = 0, 0
	if n := len(h.t); n > 0 {
		h.cpuPeak, h.memPeak = h.cpu[n-1], h.mem[n-1]
	}
}

type keyMap struct {
	Up, Down, First, Last key.Binding
	Focus, Back           key.Binding
	Pause, Reset, Scale   key.Binding
	Faster, Slower        key.Binding
	Help, Quit, ForceQuit key.Binding
}

func newKeyMap() keyMap {
	return keyMap{
		Up:        key.NewBinding(key.WithKeys("up", "k", "left", "h", "shift+tab"), key.WithHelp("↑/k", "previous")),
		Down:      key.NewBinding(key.WithKeys("down", "j", "right", "l", "tab"), key.WithHelp("↓/j", "next")),
		First:     key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		Last:      key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		Focus:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "full screen")),
		Back:      key.NewBinding(key.WithKeys("esc", "backspace"), key.WithHelp("esc", "back")),
		Pause:     key.NewBinding(key.WithKeys("space", " ", "p"), key.WithHelp("space", "pause")),
		Reset:     key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "reset peaks")),
		Scale:     key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "zoom to data / limit")),
		Faster:    key.NewBinding(key.WithKeys("-"), key.WithHelp("-", "refresh faster")),
		Slower:    key.NewBinding(key.WithKeys("+", "="), key.WithHelp("+", "refresh slower")),
		Help:      key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
		Quit:      key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
		ForceQuit: key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
	}
}

func (k keyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Up, k.Down, k.Focus, k.Back, k.Pause, k.Scale, k.Help, k.Quit}
}

func (k keyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.First, k.Last},
		{k.Focus, k.Back, k.Pause, k.Reset},
		{k.Scale, k.Faster, k.Slower},
		{k.Help, k.Quit},
	}
}

type metricsModel struct {
	src      source
	interval time.Duration
	printer  *message.Printer
	now      func() time.Time

	title  []string
	series []series
	hist   map[string]*history

	selected  int
	focused   bool
	paused    bool
	fitData   bool
	inFlight  bool
	lastFetch time.Time
	lastOK    time.Time
	fetchErr  error

	width  int
	height int
	keys   keyMap
	help   help.Model
}

func newMetricsModel(src source, interval time.Duration, printer *message.Printer, initial sample) *metricsModel {
	return &metricsModel{
		src:      src,
		interval: interval,
		printer:  printer,
		now:      time.Now,
		title:    initial.title,
		series:   initial.series,
		hist:     make(map[string]*history),
		keys:     newKeyMap(),
		help:     help.New(),
	}
}

func (m *metricsModel) Init() tea.Cmd {
	m.inFlight = true
	m.lastFetch = m.now()
	return tea.Batch(m.fetch(), m.tick())
}

func (m *metricsModel) tick() tea.Cmd {
	return tea.Tick(min(m.interval, time.Second), func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *metricsModel) fetch() tea.Cmd {
	src := m.src
	timeout := max(m.interval, minFetchTimeout)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		s, err := src.Fetch(ctx)
		return sampleMsg{sample: s, err: err}
	}
}

func (m *metricsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		cmd := m.handleKey(msg)
		return m, cmd
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tickMsg:
		cmds := []tea.Cmd{m.tick()}
		if !m.paused && !m.inFlight && m.now().Sub(m.lastFetch) >= m.interval {
			m.inFlight = true
			m.lastFetch = m.now()
			cmds = append(cmds, m.fetch())
		}
		return m, tea.Batch(cmds...)
	case sampleMsg:
		m.inFlight = false
		m.apply(msg)
	}
	return m, nil
}

func (m *metricsModel) apply(msg sampleMsg) {
	if len(msg.sample.title) > 0 {
		m.title = msg.sample.title
	}
	if len(msg.sample.series) > 0 {
		m.series = msg.sample.series
		m.selected = max(0, min(m.selected, len(m.series)-1))
	}
	m.fetchErr = msg.err
	if msg.sample.cpu == nil || m.paused {
		return
	}

	now := m.now()
	for _, s := range m.series {
		cpu, ok := msg.sample.cpu[s.name]
		if !ok {
			continue
		}
		h := m.hist[s.name]
		if h == nil {
			h = &history{}
			m.hist[s.name] = h
		}
		h.push(now, cpu, msg.sample.mem[s.name])
	}
	if msg.err == nil {
		m.lastOK = now
	}
}

func (m *metricsModel) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	last := len(m.series) - 1
	switch {
	case key.Matches(msg, m.keys.ForceQuit):
		return tea.Quit
	case key.Matches(msg, m.keys.Quit):
		if m.focused {
			m.focused = false
			return nil
		}
		return tea.Quit
	case key.Matches(msg, m.keys.Back):
		m.focused = false
		m.help.ShowAll = false
	case key.Matches(msg, m.keys.Focus):
		m.focused = !m.focused
	case key.Matches(msg, m.keys.Up):
		m.selected = max(0, m.selected-1)
	case key.Matches(msg, m.keys.Down):
		m.selected = max(0, min(last, m.selected+1))
	case key.Matches(msg, m.keys.First):
		m.selected = 0
	case key.Matches(msg, m.keys.Last):
		m.selected = max(0, last)
	case key.Matches(msg, m.keys.Pause):
		m.paused = !m.paused
	case key.Matches(msg, m.keys.Reset):
		for _, h := range m.hist {
			h.resetPeaks()
		}
	case key.Matches(msg, m.keys.Scale):
		m.fitData = !m.fitData
	case key.Matches(msg, m.keys.Faster):
		m.stepInterval(-1)
	case key.Matches(msg, m.keys.Slower):
		m.stepInterval(1)
	case key.Matches(msg, m.keys.Help):
		m.help.ShowAll = !m.help.ShowAll
	}
	return nil
}

// stepInterval selects the next smaller or larger interval.
func (m *metricsModel) stepInterval(dir int) {
	if dir > 0 {
		for _, s := range intervalSteps {
			if s > m.interval {
				m.interval = s
				return
			}
		}
		return
	}
	for _, intervalStep := range slices.Backward(intervalSteps) {
		if intervalStep < m.interval {
			m.interval = intervalStep
			return
		}
	}
}

type layoutKind int

const (
	layoutDetail  layoutKind = iota // only the selected series
	layoutStacked                   // all series with charts
	layoutSide                      // overview left, details right
	layoutSplit                     // overview top, details bottom
	layoutList                      // only the overview
)

type layout struct {
	kind  layoutKind
	listW int // layoutSide
	listH int // layoutSplit
}

func (m *metricsModel) layout(width, height int) layout {
	n := len(m.series)
	switch {
	case m.focused || n <= 1:
		return layout{kind: layoutDetail}
	case n <= maxStackedGroups && height/n >= minGroupHeight:
		return layout{kind: layoutStacked}
	case width >= sideBySideWidth:
		return layout{kind: layoutSide, listW: max(50, min(80, width*2/5))}
	}
	listH := min(n+3, max(6, height*2/5))
	if height-listH < minDetailHeight {
		return layout{kind: layoutList}
	}
	return layout{kind: layoutSplit, listH: listH}
}

func (m *metricsModel) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m *metricsModel) render() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if m.width < minWidth || m.height < minHeight {
		return fitBlock(fmt.Sprintf("Terminal too small (%dx%d).\nAt least %dx%d is required.",
			m.width, m.height, minWidth, minHeight), m.width, m.height)
	}

	header := m.header()
	m.help.SetWidth(m.width - 2)
	footer := " " + strings.ReplaceAll(m.help.View(m.keys), "\n", "\n ")
	bodyH := m.height - lipgloss.Height(header) - lipgloss.Height(footer)

	return header + "\n" + m.body(m.width, bodyH) + "\n" + footer
}

func (m *metricsModel) header() string {
	parts := make([]string, 0, len(m.title))
	for i, t := range m.title {
		if i == len(m.title)-1 {
			t = accentStyle.Render(t)
		}
		parts = append(parts, t)
	}
	left := " " + strings.Join(parts, dimStyle.Render(" › "))

	var right string
	switch {
	case m.paused:
		right = warnStyle.Bold(true).Render("⏸ paused")
	case m.lastOK.IsZero():
		right = dimStyle.Render(fmt.Sprintf("every %s · waiting for metrics…", m.interval))
	default:
		right = dimStyle.Render(fmt.Sprintf("every %s · updated %s ago", m.interval, formatAge(m.now().Sub(m.lastOK))))
	}
	head := spread(left, right+" ", m.width)
	if m.fetchErr != nil && !m.paused {
		msg := strings.ReplaceAll(m.fetchErr.Error(), "\n", " ")
		head += "\n" + warnStyle.Render(fit(" ⚠ "+msg+" — retrying", m.width))
	}
	return head
}

func (m *metricsModel) body(width, height int) string {
	if len(m.series) == 0 {
		return fitBlock("\n  "+dimStyle.Render("waiting for data…"), width, height)
	}
	l := m.layout(width, height)
	switch l.kind {
	case layoutStacked:
		n := len(m.series)
		groups := make([]string, 0, n)
		for i := range m.series {
			h := height / n
			if i == n-1 {
				h = height - (n-1)*(height/n)
			}
			groups = append(groups, m.group(i, width, h, i == m.selected))
		}
		return strings.Join(groups, "\n")
	case layoutSide:
		return lipgloss.JoinHorizontal(lipgloss.Top,
			m.overview(l.listW, height),
			m.group(m.selected, width-l.listW, height, true))
	case layoutSplit:
		return m.overview(width, l.listH) + "\n" + m.group(m.selected, width, height-l.listH, true)
	case layoutList:
		return m.overview(width, height)
	default:
		return m.group(m.selected, width, height, true)
	}
}

func levelStyle(level int) lipgloss.Style {
	switch level {
	case levelCrit:
		return critStyle
	case levelWarn:
		return warnStyle
	default:
		return dimStyle
	}
}

// group renders the charts of one series in a titled box.
func (m *metricsModel) group(i, width, height int, selected bool) string {
	s := m.series[i]
	title := boldStyle.Render(s.name)
	if s.status != "" {
		title += " " + levelStyle(s.level).Render(s.status)
	}
	if n := len(m.series); n > 1 {
		title += dimStyle.Render(fmt.Sprintf(" (%d/%d)", i+1, n))
	}

	innerW, innerH := width-2, height-2
	h := m.hist[s.name]
	var content string
	// next to each other if there is enough width, or not enough height for two charts
	if innerW >= wideGroupWidth || (innerH < 2*minPaneHeight && innerW >= 2*minPaneWidth) {
		leftW := (innerW - 1) / 2
		content = lipgloss.JoinHorizontal(lipgloss.Top,
			m.pane(paneCPU, s, h, leftW, innerH),
			fitBlock("", 1, innerH),
			m.pane(paneMem, s, h, innerW-1-leftW, innerH))
	} else {
		topH := innerH / 2
		content = m.pane(paneCPU, s, h, innerW, topH) + "\n" + m.pane(paneMem, s, h, innerW, innerH-topH)
	}
	return titledBox(title, content, width, height, selected)
}

type paneKind int

const (
	paneCPU paneKind = iota
	paneMem
)

type paneData struct {
	label    string
	values   []float64
	peak     float64
	capacity float64
	request  float64
	minRange float64
	style    lipgloss.Style
	format   valueFormat
	factor   func(ref float64) float64
}

func paneFor(kind paneKind, s series, h *history) paneData {
	if kind == paneCPU {
		d := paneData{
			label: "CPU", capacity: s.cpuCap, request: s.cpuReq, minRange: 0.01, style: cpuStyle, format: formatCPU,
			factor: cpuFactor,
		}
		if h != nil {
			d.values, d.peak = h.cpu, h.cpuPeak
		}
		return d
	}
	d := paneData{
		label: "Memory", capacity: s.memCap, request: s.memReq, minRange: 8, style: memStyle, format: formatMem,
		factor: memFactor,
	}
	if h != nil {
		d.values, d.peak = h.mem, h.memPeak
	}
	return d
}

// pane renders the statistics and the chart of one resource.
func (m *metricsModel) pane(kind paneKind, s series, h *history, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	d := paneFor(kind, s, h)
	capLabel := m.src.CapLabel()

	ref := math.Max(d.capacity, math.Max(d.peak, d.request))
	label := d.label
	if kind == paneCPU && ref >= milliCoresBelow {
		label += " (cores)"
	}
	head := d.style.Bold(true).Render(label)
	if len(d.values) == 0 {
		return fitBlock(" "+head+"\n "+dimStyle.Render("waiting for metrics…"), width, height)
	}

	curr := d.values[len(d.values)-1]
	lineStyle := d.style
	currStyle := lipgloss.NewStyle()
	if pct, ok := percentOf(curr, d.capacity); ok {
		lineStyle = usageStyle(pct)
		currStyle = lineStyle
		head += "  " + bar(pct, min(20, max(6, width/4))) + " " +
			lineStyle.Render(fmt.Sprintf("%.0f%%", pct)) + dimStyle.Render(" of "+strings.ToLower(capLabel))
	} else {
		head += dimStyle.Render("  no " + strings.ToLower(capLabel))
	}

	val := func(v float64) string {
		if v <= 0 {
			return noValue
		}
		return d.format(m.printer, v, ref)
	}
	stat := func(label, value string) string { return dimStyle.Render(label+" ") + value }
	used := stat("Used", currStyle.Bold(true).Render(d.format(m.printer, curr, ref))) + "  " +
		stat("Peak", d.format(m.printer, d.peak, ref))
	caps := stat("Request", val(d.request)) + "  " + stat(capLabel, val(d.capacity))

	lines := []string{" " + head}
	if lipgloss.Width(used)+lipgloss.Width(caps)+3 <= width {
		lines = append(lines, " "+used+"  "+caps)
	} else {
		lines = append(lines, " "+used, " "+caps)
	}

	chartH := height - len(lines) - 1
	if chartH < 3 {
		return fitBlock(strings.Join(lines, "\n"), width, height)
	}

	chart, visible, withLimit, withRequest := renderChart(chartOptions{
		width: width, height: chartH, values: d.values, capacity: d.capacity, request: d.request,
		fitData: m.fitData, minRange: d.minRange, style: lineStyle, format: d.format, factor: d.factor, printer: m.printer,
	})

	caption := ""
	if visible > 0 {
		oldest := h.t[len(h.t)-visible]
		caption = dimStyle.Render(formatAge(m.now().Sub(oldest)) + " ago")
	}
	if withLimit {
		caption += "  " + limitStyle.Render("─ "+strings.ToLower(capLabel))
	}
	if withRequest {
		caption += "  " + requestStyle.Render("─ request")
	}
	lines = append(lines, chart, spread(" "+caption, dimStyle.Render("now")+" ", width))
	return fitBlock(strings.Join(lines, "\n"), width, height)
}

// overview renders all series as a compact list with usage bars.
func (m *metricsModel) overview(width, height int) string {
	n := len(m.series)
	innerW := width - 2
	rows := max(1, height-3) // borders and column titles

	const marker = 2
	barW, withValue := 8, innerW >= 62
	if innerW < 44 {
		barW = 4
	}
	cellW := barW + 5
	if withValue {
		cellW += 9
	}
	statusW := 0
	if innerW >= 96 {
		statusW = 22
	}
	nameW := max(8, innerW-marker-statusW-2*(cellW+2)-1)

	lines := make([]string, 0, rows+1)
	titles := strings.Repeat(" ", marker) + fit("NAME", nameW)
	if statusW > 0 {
		titles += " " + fit("STATUS", statusW-1)
	}
	titles += "  " + fit("CPU", cellW) + "  " + fit("MEMORY", cellW)
	lines = append(lines, dimStyle.Render(titles))

	offset := max(0, min(m.selected-rows/2, n-rows))
	for i := offset; i < min(n, offset+rows); i++ {
		s := m.series[i]
		h := m.hist[s.name]

		line := strings.Repeat(" ", marker) + fit(s.name, nameW)
		if i == m.selected {
			line = accentStyle.Render("▶ " + fit(s.name, nameW))
		}
		if statusW > 0 {
			line += " " + levelStyle(s.level).Render(fit(s.status, statusW-1))
		}
		line += "  " + m.cell(paneFor(paneCPU, s, h), barW, withValue) +
			"  " + m.cell(paneFor(paneMem, s, h), barW, withValue)
		lines = append(lines, line)
	}

	title := boldStyle.Render(m.src.Kind())
	if n > rows {
		title += dimStyle.Render(fmt.Sprintf(" %d-%d of %d", offset+1, min(n, offset+rows), n))
	} else {
		title += dimStyle.Render(fmt.Sprintf(" (%d)", n))
	}
	return titledBox(title, strings.Join(lines, "\n"), width, height, false)
}

// cell renders the usage of one resource for the overview.
func (m *metricsModel) cell(d paneData, barW int, withValue bool) string {
	width := barW + 5
	if withValue {
		width += 9
	}
	if len(d.values) == 0 {
		return dimStyle.Render(fit(strings.Repeat("░", barW)+"    "+noValue, width))
	}
	curr := d.values[len(d.values)-1]
	value := d.format(m.printer, curr, math.Max(curr, d.capacity))

	var out string
	if pct, ok := percentOf(curr, d.capacity); ok {
		out = bar(pct, barW) + " " + usageStyle(pct).Render(fmt.Sprintf("%3.0f%%", pct))
	} else {
		out = dimStyle.Render(strings.Repeat("░", barW) + "    " + noValue)
	}
	if withValue {
		out += " " + lipgloss.PlaceHorizontal(8, lipgloss.Right, value)
	}
	return fit(out, width)
}
