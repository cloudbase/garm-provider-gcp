// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudbase/garm-provider-common/params"
	"github.com/stretchr/testify/require"
)

// runLimitSpec parses extra specs the way a create request does: JSON schema,
// validation, then the merge into a RunnerSpec.
func runLimitSpec(t *testing.T, extra string) (*RunnerSpec, error) {
	t.Helper()
	specs, err := newExtraSpecsFromBootstrapData(params.BootstrapInstance{ExtraSpecs: json.RawMessage(extra)})
	if err != nil {
		return nil, err
	}
	r := &RunnerSpec{CustomLabels: map[string]string{}}
	r.MergeExtraSpecs(specs)
	return r, nil
}

func TestMaxRunDurationParse(t *testing.T) {
	valid := map[string]int64{
		"30s":     30,
		"90m":     5400,
		"3h":      10800,
		"1.5m":    90, // fractional input, whole seconds
		"2880h":   120 * 24 * 3600,
		"1h30m5s": 5405,
	}
	for in, want := range valid {
		got, err := parseMaxRunDuration(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	invalid := []string{
		"29s",     // below 30 s
		"29999ms", // below 30 s, whole seconds
		"0",       // zero
		"-90m",    // negative
		"2880h1s", // above 120 d
		"2881h",   // above 120 d
		"3000d",   // not a Go unit
		"30.5s",   // fractional seconds
		"1500ms",  // fractional seconds (and below 30 s)
		"31s500ms",
		"90",             // no unit
		"ninety",         // garbage
		"",               // empty
		"9999999999999h", // overflow
	}
	for _, in := range invalid {
		_, err := parseMaxRunDuration(in)
		require.Error(t, err, in)
	}
}

func TestMaxRunDurationExtraSpecs(t *testing.T) {
	for _, bad := range []string{`"29s"`, `"2881h"`, `"30.5s"`, `"garbage"`, `""`, `90`, `null`} {
		_, err := runLimitSpec(t, `{"max_run_duration": `+bad+`}`)
		require.Error(t, err, bad)
	}
	for _, good := range []string{`"30s"`, `"90m"`, `"2880h"`} {
		r, err := runLimitSpec(t, `{"max_run_duration": `+good+`}`)
		require.NoError(t, err, good)
		require.NotZero(t, r.MaxRunDurationSeconds, good)
	}
	r, err := runLimitSpec(t, `{"max_run_duration": "90m"}`)
	require.NoError(t, err)
	require.Equal(t, int64(5400), r.MaxRunDurationSeconds)
}

func TestInstanceTerminationActionDefaultsToDelete(t *testing.T) {
	r, err := runLimitSpec(t, `{"max_run_duration": "90m"}`)
	require.NoError(t, err)
	require.Equal(t, "DELETE", r.InstanceTerminationAction)
	r, err = runLimitSpec(t, `{"max_run_duration": "90m", "instance_termination_action": "DELETE"}`)
	require.NoError(t, err)
	require.Equal(t, "DELETE", r.InstanceTerminationAction)
	r, err = runLimitSpec(t, `{}`)
	require.NoError(t, err)
	require.Zero(t, r.MaxRunDurationSeconds)
	require.Empty(t, r.InstanceTerminationAction)
}

func TestStopAccepted(t *testing.T) {
	r, err := runLimitSpec(t, `{"max_run_duration": "90m", "instance_termination_action": "STOP"}`)
	require.NoError(t, err)
	require.Equal(t, "STOP", r.InstanceTerminationAction)

	// an action that is neither DELETE nor STOP
	_, err = runLimitSpec(t, `{"max_run_duration": "90m", "instance_termination_action": "RESET"}`)
	require.Error(t, err)
}

func TestTerminationActionWithoutMaxRunDurationRefused(t *testing.T) {
	for _, extra := range []string{
		`{"instance_termination_action": "DELETE"}`,
		`{"instance_termination_action": "STOP"}`,
	} {
		_, err := runLimitSpec(t, extra)
		require.ErrorContains(t, err, "requires max_run_duration", extra)
	}
	require.Error(t, (&RunnerSpec{InstanceTerminationAction: "DELETE"}).ValidateScheduling())
}

func TestRunnerSpecScheduling(t *testing.T) {
	require.NoError(t, (&RunnerSpec{}).ValidateScheduling())
	require.NoError(t, (&RunnerSpec{MaxRunDurationSeconds: 30}).ValidateScheduling())
	require.NoError(t, (&RunnerSpec{MaxRunDurationSeconds: 120 * 24 * 3600}).ValidateScheduling())
	require.Error(t, (&RunnerSpec{MaxRunDurationSeconds: 29}).ValidateScheduling())
	require.Error(t, (&RunnerSpec{MaxRunDurationSeconds: 120*24*3600 + 1}).ValidateScheduling())
	require.Error(t, (&RunnerSpec{MaxRunDurationSeconds: -1}).ValidateScheduling())
	// a value whose seconds-to-nanoseconds product wraps into the valid range
	require.Error(t, (&RunnerSpec{MaxRunDurationSeconds: 36028797018964028}).ValidateScheduling())
	require.Error(t, (&RunnerSpec{MaxRunDurationSeconds: math.MaxInt64}).ValidateScheduling())
}

// runLimitSchemaFields are the extra specs whose schema text
// TestRunLimitSchemaDescriptions holds.
var runLimitSchemaFields = []string{"max_run_duration", "instance_termination_action"}

// schemaProperties returns the properties of the extra specs in the JSON
// schema that the provider publishes.
func schemaProperties(t *testing.T) map[string]map[string]any {
	t.Helper()
	raw, err := json.Marshal(generateJSONSchema())
	require.NoError(t, err)
	var doc struct {
		Properties map[string]map[string]any `json:"properties"`
		Defs       map[string]struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	if def, ok := doc.Defs["extraSpecs"]; ok {
		return def.Properties
	}
	return doc.Properties
}

// readmeSchemaProperties returns the properties of the extra specs schema that
// README.md shows.
func readmeSchemaProperties(t *testing.T) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../README.md")
	require.NoError(t, err)
	readme := string(raw)
	at := strings.Index(readme, `"$schema": "http://cloudbase.it/garm-provider-gcp/schemas/extra_specs#"`)
	require.GreaterOrEqual(t, at, 0, "README.md has no extra specs schema")
	start := strings.LastIndex(readme[:at], "```")
	require.GreaterOrEqual(t, start, 0)
	start += strings.Index(readme[start:], "\n")
	end := at + strings.Index(readme[at:], "```")
	require.Greater(t, end, at)
	var doc struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(readme[start:end]), &doc))
	return doc.Properties
}

// TestRunLimitSchemaDescriptions reads the JSON schema that the provider
// publishes. For each extra spec of the run limit, the description must be the
// whole text of the struct tag: the jsonschema tag splits at a comma, so a
// comma in a description cuts it short. README.md must show the same schema
// for these extra specs.
func TestRunLimitSchemaDescriptions(t *testing.T) {
	published := schemaProperties(t)
	readme := readmeSchemaProperties(t)
	tags := map[string]string{}
	specs := reflect.TypeOf(extraSpecs{})
	for i := 0; i < specs.NumField(); i++ {
		name, _, _ := strings.Cut(specs.Field(i).Tag.Get("json"), ",")
		tags[name] = specs.Field(i).Tag.Get("jsonschema")
	}
	for _, name := range runLimitSchemaFields {
		property, ok := published[name]
		require.True(t, ok, "the schema has no %s", name)
		// description= is the last key of the tag, and its text runs to the end
		_, want, ok := strings.Cut(tags[name], "description=")
		require.True(t, ok, "%s has no description in its jsonschema tag", name)
		require.NotEmpty(t, want, name)
		require.Equal(t, want, property["description"], "the description of %s is cut", name)
		require.True(t, strings.HasSuffix(want, "."), "the description of %s does not end a sentence", name)
		require.Equal(t, property, readme[name], "README.md shows another schema for %s", name)
	}
	description := published["max_run_duration"]["description"]
	require.Contains(t, description, "30s")
	require.Contains(t, description, "2880h")
	require.Contains(t, description, "from 30s to 2880h (120 days) inclusive")
}
