package guide

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Course is a declarative, data-driven interactive walkthrough composed of Chapters and Steps.
// New curriculum content can be authored in YAML or registered in Go without changing TUI code.
type Course struct {
	Title       string    `yaml:"title" json:"title"`
	Description string    `yaml:"description" json:"description"`
	Chapters    []Chapter `yaml:"chapters" json:"chapters"`
}

// Chapter groups related steps around one BotGate concept or flow.
type Chapter struct {
	ID      string `yaml:"id" json:"id"`
	Title   string `yaml:"title" json:"title"`
	Summary string `yaml:"summary" json:"summary"`
	Steps   []Step `yaml:"steps" json:"steps"`
}

// Step pairs a short explanation with one runnable native CLI command.
// Command supports {{var}} placeholders (e.g. {{work_id}}, {{run_id}}).
type Step struct {
	ID           string `yaml:"id" json:"id"`
	Title        string `yaml:"title" json:"title"`
	Description  string `yaml:"description" json:"description"`
	Command      string `yaml:"command" json:"command"`
	ExpectPrefix string `yaml:"expect_prefix,omitempty" json:"expect_prefix,omitempty"`
}

// LoadYAML parses a Course definition from YAML bytes.
func LoadYAML(data []byte) (*Course, error) {
	var c Course
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse guide course yaml: %w", err)
	}
	if len(c.Chapters) == 0 {
		return nil, fmt.Errorf("guide course must define at least one chapter")
	}
	return &c, nil
}

// State tracks navigation position, completion status, and dynamic session variables.
type State struct {
	Course     *Course
	ChapterIdx int
	StepIdx    int
	Completed  map[string]bool
	Vars       map[string]string
}

// NewState initializes a State positioned at the first chapter and step.
func NewState(course *Course) *State {
	if course == nil {
		course = DefaultPlaceholderCourse()
	}
	return &State{
		Course:    course,
		Completed: map[string]bool{},
		Vars:      map[string]string{},
	}
}

// CurrentChapter returns the active chapter, or nil if the course is empty.
func (s *State) CurrentChapter() *Chapter {
	if s == nil || s.Course == nil || len(s.Course.Chapters) == 0 {
		return nil
	}
	if s.ChapterIdx < 0 || s.ChapterIdx >= len(s.Course.Chapters) {
		s.ChapterIdx = 0
	}
	return &s.Course.Chapters[s.ChapterIdx]
}

// CurrentStep returns the active step inside the active chapter, or nil if empty.
func (s *State) CurrentStep() *Step {
	ch := s.CurrentChapter()
	if ch == nil || len(ch.Steps) == 0 {
		return nil
	}
	if s.StepIdx < 0 || s.StepIdx >= len(ch.Steps) {
		s.StepIdx = 0
	}
	return &ch.Steps[s.StepIdx]
}

// IsStepCompleted reports whether step has been marked completed.
func (s *State) IsStepCompleted(stepID string) bool {
	if s == nil || stepID == "" {
		return false
	}
	return s.Completed[stepID]
}

// NextStep advances to the next step, rolling over into the next chapter at chapter end.
func (s *State) NextStep() bool {
	ch := s.CurrentChapter()
	if ch == nil {
		return false
	}
	if s.StepIdx+1 < len(ch.Steps) {
		s.StepIdx++
		return true
	}
	if s.ChapterIdx+1 < len(s.Course.Chapters) {
		s.ChapterIdx++
		s.StepIdx = 0
		return true
	}
	return false
}

// PrevStep moves back one step, rolling into the end of the previous chapter at step 0.
func (s *State) PrevStep() bool {
	ch := s.CurrentChapter()
	if ch == nil {
		return false
	}
	if s.StepIdx > 0 {
		s.StepIdx--
		return true
	}
	if s.ChapterIdx > 0 {
		s.ChapterIdx--
		prev := s.Course.Chapters[s.ChapterIdx]
		if len(prev.Steps) > 0 {
			s.StepIdx = len(prev.Steps) - 1
		} else {
			s.StepIdx = 0
		}
		return true
	}
	return false
}

// NextChapter jumps to step 0 of the next chapter.
func (s *State) NextChapter() bool {
	if s == nil || s.Course == nil || s.ChapterIdx+1 >= len(s.Course.Chapters) {
		return false
	}
	s.ChapterIdx++
	s.StepIdx = 0
	return true
}

// PrevChapter jumps to step 0 of the previous chapter.
func (s *State) PrevChapter() bool {
	if s == nil || s.Course == nil || s.ChapterIdx <= 0 {
		return false
	}
	s.ChapterIdx--
	s.StepIdx = 0
	return true
}

// JumpChapter moves to a 0-based chapter index and resets to step 0.
func (s *State) JumpChapter(idx int) bool {
	if s == nil || s.Course == nil || idx < 0 || idx >= len(s.Course.Chapters) {
		return false
	}
	s.ChapterIdx = idx
	s.StepIdx = 0
	return true
}

// ResolveCommand substitutes {{key}} placeholders in step.Command from s.Vars.
// Unknown keys are preserved verbatim so the user sees what dynamic value is expected.
func (s *State) ResolveCommand(step Step) string {
	out := step.Command
	if s == nil || len(s.Vars) == 0 {
		return out
	}
	for k, v := range s.Vars {
		if v == "" {
			continue
		}
		out = strings.ReplaceAll(out, "{{"+k+"}}", v)
	}
	return out
}

// RecordCommand stores any extracted dynamic variables and marks matching steps complete.
func (s *State) RecordCommand(rawCmd string, extractedVars map[string]string) {
	if s == nil {
		return
	}
	for k, v := range extractedVars {
		if v != "" {
			s.Vars[k] = v
		}
	}
	cmd := strings.TrimSpace(rawCmd)
	cmd = strings.TrimSpace(strings.TrimPrefix(cmd, "hbots "))
	cmd = strings.TrimSpace(strings.TrimPrefix(cmd, "botgate "))
	cmd = strings.TrimSpace(strings.TrimPrefix(cmd, "demo "))
	if ch := s.CurrentChapter(); ch != nil {
		for _, st := range ch.Steps {
			expected := strings.TrimSpace(st.ExpectPrefix)
			expected = strings.TrimSpace(strings.TrimPrefix(expected, "hbots "))
			expected = strings.TrimSpace(strings.TrimPrefix(expected, "botgate "))
			expected = strings.TrimSpace(strings.TrimPrefix(expected, "demo "))
			if expected != "" && strings.HasPrefix(cmd, expected) {
				s.Completed[st.ID] = true
			}
		}
	}
}

// DefaultPlaceholderCourse returns a minimal two-chapter starter stub that exercises
// all Guide UI mechanics (navigation, click/Ctrl+F fill, dynamic vars, completion marks).
// Full curriculum content can be plugged in later via YAML or Go registration.
func DefaultPlaceholderCourse() *Course {
	return &Course{
		Title:       "BotGate Interactive Guide (Stub)",
		Description: "Placeholder course skeleton — replace or extend via guide.LoadYAML later.",
		Chapters: []Chapter{
			{
				ID:      "ch1",
				Title:   "Chapter 1 · Boot & Identity",
				Summary: "Initialize the isolated demo workspace, start the embedded server, and query your identity.",
				Steps: []Step{
					{
						ID:           "ch1-init",
						Title:        "1. Initialize Demo Workspace",
						Description:  "Create .botgate-demo/ with default config, SQLite DBs, demo identities, and starter Starlark pipelines.",
						Command:      "server init",
						ExpectPrefix: "server init",
					},
					{
						ID:           "ch1-run",
						Title:        "2. Start Server in Background",
						Description:  "Launch Core (:8080) and Demo Gateway (:8081) inside this TUI session. Exiting TUI stops them cleanly.",
						Command:      "server run",
						ExpectPrefix: "server run",
					},
					{
						ID:           "ch1-me",
						Title:        "3. Query Bot Identity",
						Description:  "Call the read-only auth.me query pipeline as sales-bot.",
						Command:      "client me --as bot",
						ExpectPrefix: "client me",
					},
				},
			},
			{
				ID:      "ch2",
				Title:   "Chapter 2 · (Placeholder)",
				Summary: "Reserved slot for future curriculum chapters (approval flow, webhook cancellation, custom pipelines).",
				Steps: []Step{
					{
						ID:           "ch2-pipes",
						Title:        "1. Inspect Available Pipelines",
						Description:  "List all Starlark pipelines loaded by the server along with their kind/mode and descriptions.",
						Command:      "client query pipeline.list --as bot",
						ExpectPrefix: "client query pipeline.list",
					},
				},
			},
		},
	}
}
