package cli

import (
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
)

type pickerItem string

func (i pickerItem) Title() string       { return string(i) }
func (pickerItem) Description() string   { return "" }
func (i pickerItem) FilterValue() string { return string(i) }

// pickerModel is a filterable list to select one of several names.
type pickerModel struct {
	list   list.Model
	choice string
}

func newPickerModel(title string, options []string) pickerModel {
	items := make([]list.Item, 0, len(options))
	for _, o := range options {
		items = append(items, pickerItem(o))
	}
	delegate := list.NewDefaultDelegate()
	delegate.ShowDescription = false
	delegate.SetSpacing(0)
	delegate.Styles.SelectedTitle = delegate.Styles.SelectedTitle.
		Foreground(colorAccent).BorderForeground(colorAccent).Bold(true)

	l := list.New(items, delegate, 0, 0)
	l.Title = title
	l.Styles.Title = boldStyle
	l.SetStatusBarItemName("option", "options")
	return pickerModel{list: l}
}

func (pickerModel) Init() tea.Cmd { return nil }

func (m pickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.list.SetSize(msg.Width, msg.Height)
		return m, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "enter":
			if !m.list.SettingFilter() {
				if item, ok := m.list.SelectedItem().(pickerItem); ok {
					m.choice = string(item)
					return m, tea.Quit
				}
			}
		}
	}
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m pickerModel) View() tea.View {
	v := tea.NewView(m.list.View())
	v.AltScreen = true
	return v
}

// runPicker lets the user select one of the options; errAborted is returned without a selection.
func runPicker(title string, options []string) (string, error) {
	res, err := newProgram(newPickerModel(title, options)).Run()
	if err != nil {
		return "", err
	}
	if m, ok := res.(pickerModel); ok && m.choice != "" {
		return m.choice, nil
	}
	return "", errAborted
}

func newProgram(m tea.Model) *tea.Program {
	return tea.NewProgram(m)
}
