package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/tcurvelo/akhq-cli/internal/akhq"
)

func newCountCmd(client *akhq.Client) *cobra.Command {
	var since string
	var where, missing []string
	var concurrency int
	countCmd := &cobra.Command{
		Use:   "count <topic>",
		Short: "Count messages since a time that match field conditions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			from, err := parseSince(since, time.Now())
			if err != nil {
				return err
			}
			eq := map[string]string{}
			var prefilter string
			for _, w := range where {
				k, v, ok := strings.Cut(w, "=")
				if !ok {
					return fmt.Errorf("--where %q: want field=value", w)
				}
				eq[k] = v
				if prefilter == "" {
					// server side is a substring match on the raw JSON; avoid "_" in it (AKHQ reads a "_X" suffix as match type)
					prefilter = fmt.Sprintf("%q:%q", k, v)
				}
			}
			parts, err := client.Partitions(args[0])
			if err != nil {
				return fmt.Errorf("error listing partitions: %v", err)
			}
			if concurrency < 1 {
				return fmt.Errorf("--concurrency %d: want 1 or more", concurrency)
			}
			parent := cmd.Context()
			if parent == nil {
				parent = context.Background() // Execute() without a context
			}
			ctx, stop := signal.NotifyContext(parent, os.Interrupt)
			defer stop()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			var (
				total    atomic.Int64
				mu       sync.Mutex // guards firstErr and stderr
				firstErr error
				wg       sync.WaitGroup
				sem      = make(chan struct{}, concurrency)
			)
			for _, p := range parts {
				sem <- struct{}{}
				if ctx.Err() != nil {
					break
				}
				wg.Go(func() {
					defer func() { <-sem }()
					scanned := 0
					err := client.Records(ctx, args[0], p, from, prefilter, func(r akhq.Record) error {
						scanned++
						var v map[string]any
						if json.Unmarshal([]byte(r.Value), &v) != nil {
							return nil // not a JSON object, cannot match
						}
						if matches(v, eq, missing) {
							total.Add(1)
						}
						return nil
					})
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						if firstErr == nil {
							firstErr = fmt.Errorf("error reading partition %d: %v", p, err)
							cancel() // stop the other partitions
						}
						return
					}
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "partition %d: %d records from server\n", p, scanned)
				})
			}
			wg.Wait()
			if firstErr != nil {
				return firstErr
			}
			if err := ctx.Err(); err != nil {
				return err // interrupted
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), total.Load())
			return err
		},
	}
	f := countCmd.Flags()
	f.StringVar(&since, "since", "1h", "window start: a duration (24h) or an RFC3339 time")
	f.StringArrayVar(&where, "where", nil, "field=value, top-level string field equals value (repeatable)")
	f.StringArrayVar(&missing, "missing", nil, "field is absent, null or empty (repeatable)")
	f.IntVar(&concurrency, "concurrency", 1, "partitions to read at once (AKHQ may not speed up; 1 is safest)")
	return countCmd
}

// parseSince returns an RFC3339 UTC time with milliseconds, the format AKHQ accepts.
func parseSince(s string, now time.Time) (string, error) {
	const layout = "2006-01-02T15:04:05.000Z"
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d).UTC().Format(layout), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "", fmt.Errorf("--since %q: want a duration like 24h or an RFC3339 time", s)
	}
	return t.UTC().Format(layout), nil
}

func matches(v map[string]any, eq map[string]string, missing []string) bool {
	for k, want := range eq {
		if s, ok := v[k].(string); !ok || s != want {
			return false
		}
	}
	for _, k := range missing {
		if x := v[k]; x != nil && x != "" {
			return false
		}
	}
	return true
}
