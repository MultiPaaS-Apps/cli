package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// actionCommands declare, change, list and delete the application's actions, and read their runs. Create,
// update, delete and runs need model.edit; list and show do not.
func actionCommands(command commandFunc) *cobra.Command {
	return group("actions", "Declare, change, list and delete the application's actions, and read their runs",
		actionList(command), actionShow(command), actionCreate(command), actionUpdate(command), actionDelete(command), actionRuns(command))
}

func actionList(command commandFunc) *cobra.Command {
	var appID string
	cmd := command("list", "List the application's actions", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		listed := []ActionParts{}
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			var err error
			listed, err = actions(ctx, client)
			return err
		})
		return map[string]any{"actions": listed}, func(out io.Writer) {
			table(out, "KEY\tNAME\tTRIGGER\tSTEPS\tID", listed, func(w ActionParts) string {
				return w.Key + "\t" + w.Name + "\t" + triggerOf(w).Kind + "\t" + fmt.Sprint(len(w.Steps)) + "\t" + w.Id
			})
		}, err
	})
	appFlag(cmd, &appID)
	return cmd
}

func actionShow(command commandFunc) *cobra.Command {
	var appID, envID, key string
	cmd := command("show <key>", "Show an action: its trigger, who it runs as and its steps", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var found ActionParts
		err := s.inEnv(ctx, appID, envID, func(client graphql.Client) error {
			var err error
			found, err = actionByKey(ctx, client, key)
			return err
		})
		return map[string]any{"action": found}, func(out io.Writer) { printAction(out, found) }, err
	})
	cmd.Args = oneID(&key)
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	return cmd
}

func actionCreate(command commandFunc) *cobra.Command {
	var appID, file string
	var dryRun bool
	cmd := command("create", "Declare an action from a definition file", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		definition, err := readDefinition(s, file)
		if err != nil {
			return nil, nil, err
		}
		var created ActionParts
		err = s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := CreateAction(ctx, client, definition, dryRun)
			if err == nil {
				created = response.CreateAction.ActionParts
			}
			return err
		})
		return actionResult(created, dryRun), func(out io.Writer) { printSaved(out, "Created", created, dryRun) }, err
	})
	appFlag(cmd, &appID)
	cmd.Flags().StringVar(&file, "file", "", "the definition file, or - for stdin")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "check the definition without saving it")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func actionUpdate(command commandFunc) *cobra.Command {
	var appID, key, file string
	var dryRun bool
	cmd := command("update <key>", "Replace an action's definition from a file", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		definition, err := readDefinition(s, file)
		if err != nil {
			return nil, nil, err
		}
		var updated ActionParts
		err = s.inApp(ctx, appID, func(client graphql.Client) error {
			found, err := actionByKey(ctx, client, key)
			if err != nil {
				return err
			}
			response, err := UpdateAction(ctx, client, found.Id, definition, dryRun)
			if err == nil {
				updated = response.UpdateAction.ActionParts
			}
			return err
		})
		return actionResult(updated, dryRun), func(out io.Writer) { printSaved(out, "Updated", updated, dryRun) }, err
	})
	cmd.Args = oneID(&key)
	appFlag(cmd, &appID)
	cmd.Flags().StringVar(&file, "file", "", "the definition file, or - for stdin")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "check the definition without saving it")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func actionDelete(command commandFunc) *cobra.Command {
	var appID, key string
	cmd := command("delete <key>", "Delete an action", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var deleted ActionParts
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			found, err := actionByKey(ctx, client, key)
			if err != nil {
				return err
			}
			response, err := DeleteAction(ctx, client, found.Id)
			if err == nil {
				deleted = response.DeleteAction.ActionParts
			}
			return err
		})
		return map[string]any{"action": deleted}, func(out io.Writer) { fmt.Fprintf(out, "Deleted action %s (%s)\n", deleted.Key, deleted.Id) }, err
	})
	cmd.Args = oneID(&key)
	appFlag(cmd, &appID)
	return cmd
}

// actionRun is one run as actions runs prints it.
type actionRun struct {
	ID             string           `json:"id"`
	Status         string           `json:"status"`
	TriggerKind    string           `json:"triggerKind"`
	Trigger        json.RawMessage  `json:"trigger"`
	RunAs          *runUser         `json:"runAs"`
	RecordsChanged int              `json:"recordsChanged"`
	CreatedAt      string           `json:"createdAt"`
	FinishedAt     *string          `json:"finishedAt"`
	FailedStep     string           `json:"failedStep"`
	Error          string           `json:"error"`
	Attempts       []runAttemptView `json:"attempts"`
}

// runAttemptView is one attempt of a run as actions runs prints it.
type runAttemptView struct {
	Attempt    int     `json:"attempt"`
	Outcome    string  `json:"outcome"`
	FailedStep string  `json:"failedStep"`
	Error      string  `json:"error"`
	StartedAt  string  `json:"startedAt"`
	FinishedAt *string `json:"finishedAt"`
}

// runUser is who a run ran as; a run's runAs is null when the caller can't resolve that user, such as one who has
// gone or one outside the caller's view.
type runUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

// ranAs is the column actions runs prints for who ran it.
func (r actionRun) ranAs() string {
	switch {
	case r.RunAs == nil:
		return "unknown user"
	case r.RunAs.Email != "":
		return r.RunAs.Email
	case r.RunAs.Name != "":
		return r.RunAs.Name
	}
	return r.RunAs.ID
}

// runOf reads a listed run through its JSON, the shape the query selects, so it needs no name for genqlient's nested types.
func runOf(item any) actionRun {
	var read struct {
		ID, Status, TriggerKind, CreatedAt string
		Trigger                            json.RawMessage
		RecordsChanged                     int
		FinishedAt                         *string
		RunAs                              *runUser
		Attempts                           []runAttempt
	}
	data, _ := json.Marshal(item)
	_ = json.Unmarshal(data, &read)
	run := actionRun{ID: read.ID, Status: read.Status, TriggerKind: read.TriggerKind, Trigger: read.Trigger,
		RunAs: read.RunAs, RecordsChanged: read.RecordsChanged, CreatedAt: read.CreatedAt, FinishedAt: read.FinishedAt}
	sorted := slices.SortedFunc(slices.Values(read.Attempts), func(a, b runAttempt) int { return cmp.Compare(a.Attempt, b.Attempt) })
	run.Attempts = make([]runAttemptView, 0, len(sorted))
	for _, attempt := range sorted {
		var failure struct{ Message string }
		_ = json.Unmarshal(attempt.Error, &failure)
		run.Attempts = append(run.Attempts, runAttemptView{Attempt: attempt.Attempt, Outcome: attempt.Outcome,
			FailedStep: attempt.FailedStepKey, Error: failure.Message, StartedAt: attempt.StartedAt, FinishedAt: attempt.FinishedAt})
	}
	if latest := len(run.Attempts) - 1; latest >= 0 {
		run.FailedStep = run.Attempts[latest].FailedStep
		run.Error = run.Attempts[latest].Error
	}
	return run
}

// runAttempt is one attempt of a run; the one with the greatest number is the latest, whatever order they are listed in.
type runAttempt struct {
	Attempt       int
	Outcome       string
	FailedStepKey string
	Error         json.RawMessage
	StartedAt     string
	FinishedAt    *string
}

func actionRuns(command commandFunc) *cobra.Command {
	var appID, envID, key string
	cmd := command("runs <key>", "List an action's runs in the environment, newest first", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		runs := []actionRun{}
		err := s.inEnv(ctx, appID, envID, func(client graphql.Client) error {
			found, err := actionByKey(ctx, client, key)
			if err != nil {
				return err
			}
			runs, err = pages(func(page PageInput) ([]actionRun, bool, error) {
				response, err := ActionRuns(ctx, client, found.Id, page)
				if err != nil {
					return nil, false, err
				}
				listed := []actionRun{}
				for _, item := range response.ActionRuns.Items {
					listed = append(listed, runOf(item))
				}
				return listed, response.ActionRuns.PageInfo.HasMore, nil
			})
			return err
		})
		return map[string]any{"runs": runs}, func(out io.Writer) {
			table(out, "WHEN\tTRIGGER\tSTATUS\tATTEMPTS\tRAN AS\tRECORDS\tFAILED STEP\tERROR", runs, func(r actionRun) string {
				return fmt.Sprintf("%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s", r.CreatedAt, r.TriggerKind, r.Status, len(r.Attempts), r.ranAs(), r.RecordsChanged, r.FailedStep, r.Error)
			})
		}, err
	})
	cmd.Args = oneID(&key)
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	return cmd
}

// actionResult is what create and update print as JSON: the action, and dryRun when nothing was saved.
func actionResult(action ActionParts, dryRun bool) map[string]any {
	result := map[string]any{"action": action}
	if dryRun {
		result["dryRun"] = true
	}
	return result
}

func printSaved(out io.Writer, verb string, action ActionParts, dryRun bool) {
	if dryRun {
		fmt.Fprintf(out, "Action %s is valid (nothing was saved)\n", action.Key)
		return
	}
	fmt.Fprintf(out, "%s action %s (%s)\n", verb, action.Key, action.Id)
}

func actions(ctx context.Context, client graphql.Client) ([]ActionParts, error) {
	response, err := Actions(ctx, client)
	if err != nil {
		return nil, err
	}
	listed := make([]ActionParts, 0, len(response.Actions))
	for _, item := range response.Actions {
		listed = append(listed, item.ActionParts)
	}
	return listed, nil
}

// actionByKey finds the action whose key is key among the application's.
func actionByKey(ctx context.Context, client graphql.Client, key string) (ActionParts, error) {
	listed, err := actions(ctx, client)
	if err != nil {
		return ActionParts{}, err
	}
	i := slices.IndexFunc(listed, func(w ActionParts) bool { return w.Key == key })
	if i < 0 {
		return ActionParts{}, &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "no action " + key}
	}
	return listed[i], nil
}

// readDefinition is the JSON in the file --file names, or on stdin for -. It is sent as the definition unchanged.
func readDefinition(s *session, file string) (json.RawMessage, error) {
	text, err := textOrFile(s.env.stdin, "", file, "--file")
	if err != nil {
		return nil, err
	}
	var definition json.RawMessage
	if err := json.Unmarshal([]byte(text), &definition); err != nil {
		return nil, fmt.Errorf("--file is not valid JSON: %w", err)
	}
	return definition, nil
}

// trigger is the part of an action's trigger the CLI prints; the server owns the rest of its shape.
type trigger struct {
	Kind     string         `json:"kind"`
	Inputs   []triggerInput `json:"inputs"`
	Cron     string         `json:"cron"`
	TimeZone string         `json:"timeZone"`
}

type triggerInput struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

func triggerOf(w ActionParts) trigger {
	var t trigger
	_ = json.Unmarshal(w.Trigger, &t)
	return t
}

// runAs is who an action's runs act as.
type runAs struct {
	Kind  string `json:"kind"`
	Role  string `json:"role"`
	Reach string `json:"reach"`
}

func runAsOf(w ActionParts) runAs {
	var r runAs
	_ = json.Unmarshal(w.RunAs, &r)
	return r
}

// reachWords says where an own role reaches; a reach this CLI doesn't know gets no words.
var reachWords = map[string]string{"allTenants": ", across every tenant", "triggerTenant": ", in the record's tenant"}

func (r runAs) line() string {
	if r.Kind == "ownRole" {
		return "Runs as its own role, " + r.Role + reachWords[r.Reach]
	}
	return "Runs as the caller"
}

func printAction(out io.Writer, w ActionParts) {
	fmt.Fprintf(out, "%s (%s)  %s\n", w.Name, w.Key, w.Id)
	if w.Description != "" {
		fmt.Fprintln(out, w.Description)
	}
	t := triggerOf(w)
	fmt.Fprintf(out, "Trigger: %s", t.Kind)
	if len(t.Inputs) > 0 {
		inputs := make([]string, 0, len(t.Inputs))
		for _, input := range t.Inputs {
			need := "optional"
			if input.Required {
				need = "required"
			}
			inputs = append(inputs, fmt.Sprintf("%s (%s, %s)", input.Key, input.Type, need))
		}
		fmt.Fprintf(out, " with inputs %s", strings.Join(inputs, ", "))
	}
	if t.Kind == "schedule" {
		fmt.Fprintf(out, " %s (%s)\nNext run: %s", t.Cron, cmp.Or(t.TimeZone, "UTC"), nextRun(w))
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, runAsOf(w).line())
	for i, step := range w.Steps {
		fmt.Fprintf(out, "%d. %s — %s\n", i+1, step.Name, step.Description)
	}
}

func nextRun(w ActionParts) string {
	if w.NextRunAt == nil {
		return "not set yet"
	}
	return *w.NextRunAt
}
