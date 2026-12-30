package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	corev1 "k8s.io/api/core/v1"
)

type fakeSource struct {
	kind   string
	sample sample
	err    error
}

func (f *fakeSource) Kind() string   { return f.kind }
func (*fakeSource) CapLabel() string { return "Limit" }
func (f *fakeSource) Fetch(context.Context) (sample, error) {
	return f.sample, f.err
}

func fakeSeries(n int) []series {
	result := make([]series, 0, n)
	for i := range n {
		result = append(result, series{
			name: fmt.Sprintf("item-%02d", i), cpuCap: 1, memCap: 2048, cpuReq: 0.25, memReq: 512, status: "Running",
		})
	}
	return result
}

// newTestModel returns a model with n series and the given number of samples applied.
func newTestModel(t *testing.T, n, samples, width, height int) *metricsModel {
	t.Helper()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{kind: "Containers", sample: sample{title: []string{"ctx", "ns", "pod"}, series: fakeSeries(n)}}
	m := newMetricsModel(src, time.Second, message.NewPrinter(language.English), src.sample)
	m.now = func() time.Time { return now }
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	for i := range samples {
		now = now.Add(time.Second)
		smp := src.sample
		smp.cpu = map[string]float64{}
		smp.mem = map[string]float64{}
		for j, s := range smp.series {
			smp.cpu[s.name] = 0.3 + 0.2*math.Sin(float64(i+j)/5)
			smp.mem[s.name] = 600 + float64(i*10+j*100)
		}
		m.Update(sampleMsg{sample: smp})
	}
	return m
}

func press(m *metricsModel, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		code, _ := utf8.DecodeRuneInString(k)
		msg := tea.KeyPressMsg{Text: k, Code: code}
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "space":
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		case "ctrl+c":
			msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		}
		_, cmd = m.Update(msg)
	}
	return cmd
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// assertFrame verifies that the rendered screen exactly fills the terminal.
func assertFrame(t *testing.T, m *metricsModel) string {
	t.Helper()
	out := m.render()
	lines := strings.Split(out, "\n")
	if len(lines) != m.height {
		t.Errorf("rendered %d lines, want %d", len(lines), m.height)
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > m.width {
			t.Errorf("line %d is %d cells wide, want at most %d: %q", i, w, m.width, ansi.Strip(l))
		}
	}
	if os.Getenv("KM_DUMP") != "" {
		fmt.Printf("\n--- %s ---\n%s\n", t.Name(), out)
	}
	return ansi.Strip(out)
}

func TestRenderFitsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		series, samples, w, h    int
		focused, help, withError bool
	}{
		{name: "single", series: 1, samples: 40, w: 120, h: 30},
		{name: "single narrow", series: 1, samples: 40, w: 60, h: 24},
		{name: "two stacked", series: 2, samples: 40, w: 140, h: 40},
		{name: "two small", series: 2, samples: 40, w: 80, h: 20},
		{name: "many side by side", series: 40, samples: 40, w: 180, h: 40},
		{name: "many split", series: 40, samples: 40, w: 100, h: 40},
		{name: "many list only", series: 40, samples: 40, w: 60, h: 14},
		{name: "focused", series: 40, samples: 300, w: 100, h: 30, focused: true},
		{name: "help and error", series: 5, samples: 3, w: 90, h: 30, help: true, withError: true},
		{name: "no samples", series: 3, samples: 0, w: 90, h: 30},
		{name: "minimum", series: 3, samples: 5, w: minWidth, h: minHeight},
		{name: "too small", series: 3, samples: 5, w: 30, h: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(t, tc.series, tc.samples, tc.w, tc.h)
			m.focused = tc.focused
			m.help.ShowAll = tc.help
			if tc.withError {
				m.fetchErr = errors.New("metrics unavailable")
			}
			assertFrame(t, m)
		})
	}
}

func TestLayout(t *testing.T) {
	for _, tc := range []struct {
		series, w, h int
		focused      bool
		want         layoutKind
	}{
		{series: 1, w: 80, h: 20, want: layoutDetail},
		{series: 2, w: 80, h: 40, want: layoutStacked},
		{series: 2, w: 80, h: 20, want: layoutSplit},
		{series: 4, w: 80, h: 40, want: layoutSplit},
		{series: 4, w: 160, h: 40, want: layoutSide},
		{series: 40, w: 80, h: 14, want: layoutList},
		{series: 40, w: 160, h: 40, focused: true, want: layoutDetail},
	} {
		m := newTestModel(t, tc.series, 0, tc.w, tc.h)
		m.focused = tc.focused
		if got := m.layout(tc.w, tc.h).kind; got != tc.want {
			t.Errorf("layout(%d series, %dx%d, focused=%v) = %v, want %v", tc.series, tc.w, tc.h, tc.focused, got, tc.want)
		}
	}
}

func TestContent(t *testing.T) {
	m := newTestModel(t, 1, 20, 120, 30)
	out := assertFrame(t, m)
	for _, want := range []string{
		"ctx › ns › pod", "item-00", "Running", "CPU", "Memory", "of limit",
		"Used", "Peak", "Request 250m", "Limit 1,000m", "Limit 2.00Gi", "─ limit", "─ request", "now", "updated 0s ago",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q\n%s", want, out)
		}
	}

	m = newTestModel(t, 40, 5, 100, 40)
	press(m, "G")
	out = assertFrame(t, m)
	for _, want := range []string{"Containers", "of 40", "▶ item-39", "NAME", "MEMORY", "(40/40)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q\n%s", want, out)
		}
	}
}

func TestKeys(t *testing.T) {
	m := newTestModel(t, 3, 2, 100, 40)

	press(m, "down", "j", "j", "tab")
	if m.selected != 2 {
		t.Errorf("selected = %d, want 2", m.selected)
	}
	press(m, "up", "k", "k")
	if m.selected != 0 {
		t.Errorf("selected = %d, want 0", m.selected)
	}
	press(m, "G")
	if m.selected != 2 {
		t.Errorf("selected = %d, want 2", m.selected)
	}
	press(m, "g")
	if m.selected != 0 {
		t.Errorf("selected = %d, want 0", m.selected)
	}

	press(m, "enter")
	if !m.focused {
		t.Error("enter should focus")
	}
	if cmd := press(m, "q"); isQuit(cmd) || m.focused {
		t.Error("q should leave the focus without quitting")
	}
	if cmd := press(m, "q"); !isQuit(cmd) {
		t.Error("q should quit")
	}
	press(m, "enter")
	if cmd := press(m, "ctrl+c"); !isQuit(cmd) {
		t.Error("ctrl+c should always quit")
	}
	press(m, "esc")
	if m.focused {
		t.Error("esc should leave the focus")
	}

	press(m, "space")
	if !m.paused {
		t.Error("space should pause")
	}
	before := len(m.hist["item-00"].t)
	m.Update(sampleMsg{sample: sample{cpu: map[string]float64{"item-00": 1}, mem: map[string]float64{"item-00": 1}}})
	if len(m.hist["item-00"].t) != before {
		t.Error("samples must be ignored while paused")
	}
	if _, cmd := m.Update(tickMsg(time.Now())); cmd == nil {
		t.Error("ticks must continue while paused")
	}
	press(m, "space")

	press(m, "z", "?")
	if !m.fitData || !m.help.ShowAll {
		t.Error("z should toggle the scale and ? the help")
	}

	press(m, "+", "+")
	if m.interval != 5*time.Second {
		t.Errorf("interval = %s, want 5s", m.interval)
	}
	press(m, "-", "-", "-")
	if m.interval != time.Second {
		t.Errorf("interval = %s, want 1s", m.interval)
	}

	m.hist["item-00"].cpuPeak = 99
	press(m, "r")
	if m.hist["item-00"].cpuPeak == 99 {
		t.Error("r should reset the peaks")
	}
}

func TestFetchErrorsAreNotFatal(t *testing.T) {
	m := newTestModel(t, 2, 3, 100, 40)
	m.Update(sampleMsg{err: errors.New("connection refused")})
	out := assertFrame(t, m)
	if !strings.Contains(out, "connection refused — retrying") {
		t.Errorf("error is not shown:\n%s", out)
	}
	if len(m.series) != 2 {
		t.Error("series must be kept on errors")
	}

	// the next tick fetches again
	m.lastFetch = m.now().Add(-time.Minute)
	if _, cmd := m.Update(tickMsg(time.Now())); cmd == nil || !m.inFlight {
		t.Error("expected a new fetch after an error")
	}
	// no second fetch while one is in flight
	m.lastFetch = m.now().Add(-time.Minute)
	m.Update(tickMsg(time.Now()))
	m.Update(sampleMsg{sample: sample{cpu: map[string]float64{"item-00": 0.5}, mem: map[string]float64{"item-00": 5}}})
	if m.fetchErr != nil || m.inFlight {
		t.Error("error must be cleared by a successful fetch")
	}
}

func TestSeriesChange(t *testing.T) {
	m := newTestModel(t, 5, 2, 100, 40)
	press(m, "G")
	m.Update(sampleMsg{sample: sample{title: []string{"ctx", "ns", "other"}, series: fakeSeries(2)}})
	if m.selected != 1 {
		t.Errorf("selected = %d, want 1", m.selected)
	}
	if out := assertFrame(t, m); !strings.Contains(out, "other") {
		t.Errorf("title is not updated:\n%s", out)
	}
}

func TestHistoryIsBounded(t *testing.T) {
	h := &history{}
	for i := range maxHistory + 100 {
		h.push(time.Time{}, float64(i), float64(i))
	}
	if len(h.t) != maxHistory || len(h.cpu) != maxHistory || len(h.mem) != maxHistory {
		t.Errorf("history has %d entries, want %d", len(h.t), maxHistory)
	}
	if h.cpu[len(h.cpu)-1] != float64(maxHistory+99) {
		t.Error("the newest value must be kept")
	}
}

func TestFormat(t *testing.T) {
	p := message.NewPrinter(language.English)
	for _, tc := range []struct{ got, want string }{
		{formatCPU(p, 0.25, 0.5), "250m"},
		{formatCPU(p, 1.5, 2), "1,500m"},
		{formatCPU(p, 0.25, 16), "0.25"},
		{formatMem(p, 50, 512), "50Mi"},
		{formatMem(p, 1536, 2048), "1.50Gi"},
		{formatAge(45 * time.Second), "45s"},
		{formatAge(150 * time.Second), "2m30s"},
		{formatAge(65 * time.Minute), "1h05m"},
		{ansi.Strip(fit("abcdefgh", 5)), "abcd…"},
		{fit("ab", 4), "ab  "},
		{ansi.Strip(bar(50, 4)), "██░░"},
		{ansi.Strip(bar(1, 4)), "█░░░"},
		{ansi.Strip(bar(250, 4)), "████"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestTitledBox(t *testing.T) {
	out := ansi.Strip(titledBox("a very long title that does not fit", "x", 20, 4, false))
	lines := strings.Split(out, "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4", len(lines))
	}
	for _, l := range lines {
		if w := lipgloss.Width(l); w != 20 {
			t.Errorf("line %q is %d wide, want 20", l, w)
		}
	}
	if !strings.Contains(lines[0], "a very long t…") {
		t.Errorf("title is not truncated: %q", lines[0])
	}
}

func TestNumberLanguage(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(k string) string { return values[k] }
	}
	for _, tc := range []struct {
		flag string
		env  map[string]string
		want string
	}{
		{flag: "de-CH", env: map[string]string{"LANG": "en_US.UTF-8"}, want: "de-CH"},
		{env: map[string]string{"LANG": "de_CH.UTF-8"}, want: "de-CH"},
		{env: map[string]string{"LANG": "en_US.UTF-8", "LC_NUMERIC": "fr_FR.UTF-8@euro"}, want: "fr-FR"},
		{env: map[string]string{"LANG": "C"}, want: "en"},
		{env: map[string]string{"LC_ALL": "POSIX", "LANG": "C.UTF-8"}, want: "en"},
		{flag: "not a language", want: "en"},
		{want: "en"},
	} {
		if got := numberLanguage(tc.flag, env(tc.env)).String(); got != tc.want {
			t.Errorf("numberLanguage(%q, %v) = %q, want %q", tc.flag, tc.env, got, tc.want)
		}
	}
}

func TestContainerStatus(t *testing.T) {
	oom := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}
	for _, tc := range []struct {
		status corev1.ContainerStatus
		want   string
		level  int
	}{
		{
			status: corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			want:   "Running", level: levelOK,
		},
		{
			status: corev1.ContainerStatus{
				State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				RestartCount: 3, LastTerminationState: oom,
			},
			want: "Running · 3 restarts · last: OOMKilled", level: levelCrit,
		},
		{
			status: corev1.ContainerStatus{
				State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				RestartCount: 1,
			},
			want: "CrashLoopBackOff · 1 restart", level: levelCrit,
		},
		{
			status: corev1.ContainerStatus{
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
			},
			want: "ContainerCreating", level: levelWarn,
		},
	} {
		got, level := containerStatus(tc.status)
		if got != tc.want || level != tc.level {
			t.Errorf("containerStatus() = %q, %d, want %q, %d", got, level, tc.want, tc.level)
		}
	}
}

func TestPodSeries(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init"}, {Name: "sidecar", RestartPolicy: &always}},
			Containers:     []corev1.Container{{Name: "app"}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}
	got := podSeries(pod)
	if len(got) != 2 || got[0].name != "sidecar" || got[1].name != "app" {
		t.Fatalf("unexpected series: %+v", got)
	}
	if got[1].status != "Pending" || got[1].cpuCap != 0 {
		t.Errorf("unexpected series: %+v", got[1])
	}

	containerName = "app"
	defer func() { containerName = "" }()
	if got := podSeries(pod); len(got) != 1 || got[0].name != "app" {
		t.Errorf("unexpected series: %+v", got)
	}
}

func TestNodeStatus(t *testing.T) {
	node := &corev1.Node{}
	node.Labels = map[string]string{nodeRoleLabelPrefix + "control-plane": ""}
	node.Status.Conditions = []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse},
	}
	if got, level := nodeStatus(node); got != "Ready · control-plane" || level != levelOK {
		t.Errorf("nodeStatus() = %q, %d", got, level)
	}

	node.Spec.Unschedulable = true
	node.Status.Conditions[1].Status = corev1.ConditionTrue
	if got, level := nodeStatus(node); got != "Ready · SchedulingDisabled · MemoryPressure · control-plane" ||
		level != levelWarn {
		t.Errorf("nodeStatus() = %q, %d", got, level)
	}

	node.Status.Conditions[0].Status = corev1.ConditionFalse
	if got, level := nodeStatus(node); !strings.HasPrefix(got, "NotReady") || level != levelCrit {
		t.Errorf("nodeStatus() = %q, %d", got, level)
	}
}
