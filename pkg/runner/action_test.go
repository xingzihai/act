package runner

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nektos/act/pkg/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

type closerMock struct {
	mock.Mock
}

func (m *closerMock) Close() error {
	m.Called()
	return nil
}

func TestActionReader(t *testing.T) {
	yaml := strings.ReplaceAll(`
name: 'name'
runs:
	using: 'node16'
	main: 'main.js'
`, "\t", "  ")

	table := []struct {
		name        string
		step        *model.Step
		filename    string
		fileContent string
		expected    *model.Action
	}{
		{
			name:        "readActionYml",
			step:        &model.Step{},
			filename:    "action.yml",
			fileContent: yaml,
			expected: &model.Action{
				Name: "name",
				Runs: model.ActionRuns{
					Using:  "node16",
					Main:   "main.js",
					PreIf:  "always()",
					PostIf: "always()",
				},
			},
		},
		{
			name:        "readActionYaml",
			step:        &model.Step{},
			filename:    "action.yaml",
			fileContent: yaml,
			expected: &model.Action{
				Name: "name",
				Runs: model.ActionRuns{
					Using:  "node16",
					Main:   "main.js",
					PreIf:  "always()",
					PostIf: "always()",
				},
			},
		},
		{
			name:        "readDockerfile",
			step:        &model.Step{},
			filename:    "Dockerfile",
			fileContent: "FROM ubuntu:20.04",
			expected: &model.Action{
				Name: "(Synthetic)",
				Runs: model.ActionRuns{
					Using: "docker",
					Image: "Dockerfile",
				},
			},
		},
		{
			name: "readWithArgs",
			step: &model.Step{
				With: map[string]string{
					"args": "cmd",
				},
			},
			expected: &model.Action{
				Name: "(Synthetic)",
				Inputs: map[string]model.Input{
					"cwd": {
						Description: "(Actual working directory)",
						Required:    false,
						Default:     "actionDir/actionPath",
					},
					"command": {
						Description: "(Actual program)",
						Required:    false,
						Default:     "cmd",
					},
				},
				Runs: model.ActionRuns{
					Using: "node12",
					Main:  "trampoline.js",
				},
			},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			closerMock := &closerMock{}

			readFile := func(filename string) (io.Reader, io.Closer, error) {
				if tt.filename != filename {
					return nil, nil, fs.ErrNotExist
				}

				return strings.NewReader(tt.fileContent), closerMock, nil
			}

			writeFile := func(filename string, _ []byte, perm fs.FileMode) error {
				assert.Equal(t, "actionDir/actionPath/trampoline.js", filename)
				assert.Equal(t, fs.FileMode(0400), perm)
				return nil
			}

			if tt.filename != "" {
				closerMock.On("Close")
			}

			action, err := readActionImpl(context.Background(), tt.step, "actionDir", "actionPath", readFile, writeFile)

			assert.Nil(t, err)
			assert.Equal(t, tt.expected, action)

			closerMock.AssertExpectations(t)
		})
	}
}

func TestActionRunner(t *testing.T) {
	table := []struct {
		name        string
		step        actionStep
		expectedEnv map[string]string
	}{
		{
			name: "with-input",
			step: &stepActionRemote{
				Step: &model.Step{
					Uses: "org/repo/path@ref",
				},
				RunContext: &RunContext{
					Config: &Config{},
					Run: &model.Run{
						JobID: "job",
						Workflow: &model.Workflow{
							Jobs: map[string]*model.Job{
								"job": {
									Name: "job",
								},
							},
						},
					},
					nodeToolFullPath: "node",
				},
				action: &model.Action{
					Inputs: map[string]model.Input{
						"key": {
							Default: "default value",
						},
					},
					Runs: model.ActionRuns{
						Using: "node16",
					},
				},
				env: map[string]string{},
			},
			expectedEnv: map[string]string{"INPUT_KEY": "default value"},
		},
		{
			name: "restore-saved-state",
			step: &stepActionRemote{
				Step: &model.Step{
					ID:   "step",
					Uses: "org/repo/path@ref",
				},
				RunContext: &RunContext{
					ActionPath: "path",
					Config:     &Config{},
					Run: &model.Run{
						JobID: "job",
						Workflow: &model.Workflow{
							Jobs: map[string]*model.Job{
								"job": {
									Name: "job",
								},
							},
						},
					},
					CurrentStep: "post-step",
					StepResults: map[string]*model.StepResult{
						"step": {},
					},
					IntraActionState: map[string]map[string]string{
						"step": {
							"name": "state value",
						},
					},
					nodeToolFullPath: "node",
				},
				action: &model.Action{
					Runs: model.ActionRuns{
						Using: "node16",
					},
				},
				env: map[string]string{},
			},
			expectedEnv: map[string]string{"STATE_name": "state value"},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create a temporary directory with the main script file
			// This is needed because runActionImpl now checks if the file exists
			tempDir := t.TempDir()
			actionDir := filepath.Join(tempDir, "action")
			if err := os.MkdirAll(actionDir, 0755); err != nil {
				t.Fatalf("Failed to create action directory: %v", err)
			}
			// Create the main script file (empty) so the file existence check passes
			if tt.step.getActionModel().Runs.Main != "" {
				mainScript := filepath.Join(actionDir, tt.step.getActionModel().Runs.Main)
				if err := os.WriteFile(mainScript, []byte(""), 0644); err != nil {
					t.Fatalf("Failed to create main script: %v", err)
				}
			} else {
				// Default main script for node actions
				if err := os.WriteFile(filepath.Join(actionDir, "main.js"), []byte(""), 0644); err != nil {
					t.Fatalf("Failed to create main script: %v", err)
				}
				// Update the action to have a main script
				tt.step.getActionModel().Runs.Main = "main.js"
			}

			cm := &containerMock{}
			cm.On("CopyDir", mock.Anything, mock.Anything, false).Return(func(_ context.Context) error { return nil })

			envMatcher := mock.MatchedBy(func(env map[string]string) bool {
				for k, v := range tt.expectedEnv {
					if env[k] != v {
						return false
					}
				}
				return true
			})

			cm.On("Exec", []string{"node", mock.Anything}, envMatcher, "", "").Return(func(_ context.Context) error { return nil })

			tt.step.getRunContext().JobContainer = cm

			err := runActionImpl(tt.step, actionDir, newRemoteAction("org/repo/path@ref"))(ctx)

			assert.Nil(t, err)
			cm.AssertExpectations(t)
		})
	}
}

func TestActionRunnerMissingMainScript(t *testing.T) {
	ctx := context.Background()

	// Create a temporary directory without the main script file
	tempDir := t.TempDir()
	actionDir := filepath.Join(tempDir, "action")
	if err := os.MkdirAll(actionDir, 0755); err != nil {
		t.Fatalf("Failed to create action directory: %v", err)
	}
	// Don't create dist/index.js - this is the missing file scenario

	step := &stepActionRemote{
		Step: &model.Step{
			Uses: "test/action@v1",
		},
		RunContext: &RunContext{
			Config: &Config{},
			Run: &model.Run{
				JobID: "job",
				Workflow: &model.Workflow{
					Jobs: map[string]*model.Job{
						"job": {
							Name: "job",
						},
					},
				},
			},
			nodeToolFullPath: "node",
		},
		action: &model.Action{
			Runs: model.ActionRuns{
				Using: "node16",
				Main:  "dist/index.js", // This file doesn't exist
			},
		},
		env: map[string]string{},
	}

	cm := &containerMock{}
	step.getRunContext().JobContainer = cm

	err := runActionImpl(step, actionDir, newRemoteAction("test/action@v1"))(ctx)

	// Should return an error with a helpful message
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "does not exist in the cloned repository")
	assert.Contains(t, err.Error(), "dist/index.js")
	assert.Contains(t, err.Error(), ".gitignore")
}
