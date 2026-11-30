package executor

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// runNeighProbe runs the batch of planNeighProbe and reports the entries the kernel refused because there was nothing
// to ask (NeighProbeResult): `ip -force -batch` prints the kernel's answer to a line and then "Command failed -:N" with
// the line's number. An entry that was gone or had no MAC address any more is not an error; any other answer is, and so
// is a message that belongs to no line (the namespace could not be entered, for one).
func (e *Executor) runNeighProbe(ctx context.Context, o *NeighProbe) (json.RawMessage, error) {
	cmd := planNeighProbe(o)[0].Cmd
	r, err := e.run.Run(ctx, cmd)
	if err != nil {
		return nil, err
	}
	var res NeighProbeResult
	if r.Exit != 0 {
		missed, ok := neighProbeMissed(r.Stderr, len(o.Entries))
		if !ok {
			return nil, &CommandError{Cmd: cmd, Exit: r.Exit, Stderr: r.Stderr}
		}
		res.Missed = missed
	}
	return json.Marshal(res)
}

// neighProbeMissed reads the stderr of a neigh_probe batch of n lines: the indices of the lines that failed, and
// whether every failure only said that there was nothing to ask.
func neighProbeMissed(stderr string, n int) ([]int, bool) {
	var missed []int
	answer := "" // the kernel's answer to the line whose "Command failed" comes next
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "Command failed -:"):
			i, err := strconv.Atoi(strings.TrimPrefix(line, "Command failed -:"))
			if err != nil || i < 1 || i > n || answer == "" {
				return nil, false
			}
			missed = append(missed, i-1)
			answer = ""
		case answer != "":
			return nil, false // two answers for one line
		case strings.HasSuffix(line, "No such file or directory"), strings.HasSuffix(line, "No link layer address given."):
			answer = line
		default:
			return nil, false
		}
	}
	return missed, answer == "" && len(missed) > 0
}
