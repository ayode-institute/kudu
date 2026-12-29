// © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
// SPDX-License-Identifier: MIT
//
// Licensed under the MIT License. See LICENSE in the repository root.
// https://ayode.institute

// Command kudu manages durable, auditable leases over named resources with the
// live document stored in a mounted Sassaby filesystem and history in flat
// append-only segments.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ayode-institute/kudu"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stdout)
		return 0
	}
	switch args[0] {
	case "--help", "-h", "help":
		usage(stdout)
		return 0
	case "--license":
		fmt.Fprint(stdout, kudu.LicenseText())
		return 0
	case "--version", "version":
		fmt.Fprintln(stdout, kudu.Version)
		return 0
	}
	ctx := context.Background()
	switch args[0] {
	case "init":
		return cmdInit(ctx, args[1:], stdout, stderr)
	case "acquire":
		return cmdAcquire(ctx, args[1:], stdout, stderr)
	case "renew":
		return cmdRenew(ctx, args[1:], stdout, stderr)
	case "release":
		return cmdRelease(ctx, args[1:], stdout, stderr)
	case "break":
		return cmdBreak(ctx, args[1:], stdout, stderr)
	case "shrink":
		return cmdShrink(ctx, args[1:], stdout, stderr)
	case "expand":
		return cmdExpand(ctx, args[1:], stdout, stderr)
	case "verify":
		return cmdVerify(ctx, args[1:], stdout, stderr)
	case "status":
		return cmdStatus(ctx, args[1:], stdout, stderr)
	case "history":
		return cmdHistory(ctx, args[1:], stdout, stderr)
	case "explain":
		return cmdExplain(ctx, args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "kudu: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: kudu <command> [flags]

Commands:
  init        create the lease directory and document
  acquire     acquire a lease or lock over one or more resources
  renew       extend a lease or send a lock heartbeat
  release   release a held claim
  break     break a lock with evidence, without acquiring it
  shrink    drop resources from a held claim
  expand    add resources to a held lease
  verify    check whether a lease currently holds resources
  status    show current leases
  history   show recorded transitions
  explain   show one lease's lifecycle
  doctor    check the live document against its history

  kudu --license
  kudu --version

Every command accepts --root (or KUDU_ROOT), the mounted store root, and
--history-dir (or KUDU_HISTORY_DIR), the append-only flat history directory.
Without --history-dir, legacy Sassaby history tables remain in use.
`)
}

type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func addRoot(fs *flag.FlagSet) *string {
	return fs.String("root", os.Getenv("KUDU_ROOT"), "mounted store root (or KUDU_ROOT)")
}

func addHistoryDir(fs *flag.FlagSet) *string {
	return fs.String("history-dir", os.Getenv("KUDU_HISTORY_DIR"), "append-only flat history directory (or KUDU_HISTORY_DIR)")
}

func openClient(root, historyDir string) (*kudu.Client, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("%w: --root is required", kudu.ErrInvalidRequest)
	}
	return kudu.OpenSassaby(root, kudu.Options{HistoryDir: historyDir})
}

func fail(stderr io.Writer, err error) int {
	message := err.Error()
	if !strings.HasPrefix(message, "kudu:") {
		message = "kudu: " + message
	}
	fmt.Fprintln(stderr, message)
	return exitCode(err)
}

func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, kudu.ErrDenied),
		errors.Is(err, kudu.ErrQueueRequired),
		errors.Is(err, kudu.ErrReclaim),
		errors.Is(err, kudu.ErrLockNotSuspect):
		return 3
	case errors.Is(err, kudu.ErrLeaseNotFound),
		errors.Is(err, kudu.ErrLeaseExpired),
		errors.Is(err, kudu.ErrTokenMismatch),
		errors.Is(err, kudu.ErrWaitNotFound),
		errors.Is(err, kudu.ErrWaitExpired),
		errors.Is(err, kudu.ErrWaitTokenMismatch):
		return 4
	case errors.Is(err, kudu.ErrAlreadyInitialized),
		errors.Is(err, kudu.ErrIncompleteInit):
		return 6
	case errors.Is(err, kudu.ErrInvalidRequest),
		errors.Is(err, kudu.ErrInvalidResource):
		return 2
	case errors.Is(err, kudu.ErrNotMounted),
		errors.Is(err, kudu.ErrCorruptState),
		errors.Is(err, kudu.ErrUnsupportedState),
		errors.Is(err, kudu.ErrContended),
		errors.Is(err, kudu.ErrHistory),
		errors.Is(err, kudu.ErrNotFound):
		return 5
	default:
		return 1
	}
}

func printJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func parseLabels(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key, text, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%w: --label requires key=value", kudu.ErrInvalidRequest)
		}
		labels[key] = text
	}
	return labels, nil
}

func writeToken(path, token string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func readToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%w: --token-file is required", kudu.ErrInvalidRequest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%w: token file %s is empty", kudu.ErrInvalidRequest, path)
	}
	return token, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func grantResources(grants []kudu.ResourceGrant) []string {
	names := make([]string, 0, len(grants))
	for _, grant := range grants {
		names = append(names, grant.Resource)
	}
	return names
}

func cmdInit(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("init", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	state, err := client.Init(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if *jsonOut {
		if err := printJSON(stdout, state); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "initialized %s at sequence %d\n", *root, state.Seq)
	return 0
}

func cmdAcquire(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("acquire", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	var resources stringList
	fs.Var(&resources, "resource", "resource name (repeatable)")
	ttl := fs.Duration("ttl", 0, "lease lifetime (default 15m; leases only)")
	mode := fs.String("mode", "", "claim mode: lease or lock (default lease)")
	suspectAfter := fs.Duration("suspect-after", 0, "lock heartbeat window (default 15m; locks only)")
	reclaimID := fs.String("reclaim", "", "suspect lock id to break and replace (lock mode only)")
	evidenceKind := fs.String("evidence-kind", "", "reclaim evidence: process-gone, boot-changed, holder-stopped (operator is refused; use break)")
	evidenceDetail := fs.String("evidence-detail", "", "reclaim evidence detail")
	producer := fs.String("producer", "", "opaque caller identity (required)")
	subject := fs.String("subject", "", "opaque subject")
	runID := fs.String("run", "", "opaque run identity")
	instance := fs.String("instance", "", "opaque instance identity")
	var labels stringList
	fs.Var(&labels, "label", "key=value metadata (repeatable)")
	purpose := fs.String("purpose", "", "free-form purpose")
	tokenFile := fs.String("token-file", "", "write the holder token to this file (0600)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	parsedLabels, err := parseLabels(labels)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	request := kudu.AcquireRequest{
		Resources:    resources,
		Mode:         *mode,
		TTL:          *ttl,
		SuspectAfter: *suspectAfter,
		Holder: kudu.HolderInput{
			Producer: *producer,
			Subject:  *subject,
			Run:      *runID,
			Instance: *instance,
			Labels:   parsedLabels,
		},
		Purpose: *purpose,
	}
	if *reclaimID != "" {
		request.Reclaim = &kudu.Reclaim{
			LeaseID:  *reclaimID,
			Evidence: kudu.Evidence{Kind: *evidenceKind, Detail: *evidenceDetail},
		}
	}
	grant, err := client.Acquire(ctx, request)
	if err != nil {
		return fail(stderr, err)
	}
	output := struct {
		kudu.Grant
		TokenFile string `json:"tokenFile,omitempty"`
	}{Grant: grant}
	if *tokenFile != "" {
		if err := writeToken(*tokenFile, grant.Token); err != nil {
			// The lease is already committed; releasing it prevents an
			// unrenewable lease from blocking the resources.
			_, _ = client.Release(ctx, kudu.ReleaseRequest{LeaseID: grant.Lease.ID, Token: grant.Token})
			return fail(stderr, err)
		}
		output.Grant.Token = ""
		output.TokenFile = *tokenFile
	}
	if grant.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", grant.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, output); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "lease %s acquired\n", grant.Lease.ID)
	fmt.Fprintf(stdout, "resources: %s\n", strings.Join(grantResources(grant.Lease.Resources), ", "))
	fmt.Fprintf(stdout, "expires: %s\n", formatTime(grant.Lease.ExpiresAt))
	fences := make([]string, 0, len(grant.Lease.Resources))
	for _, resource := range grant.Lease.Resources {
		fences = append(fences, fmt.Sprintf("%s=%d", resource.Resource, resource.Fence))
	}
	fmt.Fprintf(stdout, "fences: %s\n", strings.Join(fences, ", "))
	if *tokenFile != "" {
		fmt.Fprintf(stdout, "token written to %s\n", *tokenFile)
	} else {
		fmt.Fprintf(stdout, "token: %s\n", grant.Token)
		fmt.Fprintln(stdout, "store the token; it is shown once and cannot be recovered")
	}
	return 0
}

func cmdRenew(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("renew", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lease id")
	tokenFile := fs.String("token-file", "", "file holding the holder token")
	ttl := fs.Duration("ttl", 0, "new lifetime (zero keeps the current lifetime)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Renew(ctx, kudu.RenewRequest{LeaseID: *leaseID, Token: token, TTL: *ttl})
	if err != nil {
		return fail(stderr, err)
	}
	if result.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", result.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "lease %s renewed until %s\n", result.Lease.ID, formatTime(result.Lease.ExpiresAt))
	return 0
}

func cmdRelease(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("release", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lease id")
	tokenFile := fs.String("token-file", "", "file holding the holder token")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Release(ctx, kudu.ReleaseRequest{LeaseID: *leaseID, Token: token})
	if err != nil {
		return fail(stderr, err)
	}
	if result.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", result.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "lease %s released after %s\n", result.Lease.ID, time.Duration(result.HoldMillis)*time.Millisecond)
	return 0
}

func cmdBreak(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("break", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lock id")
	kind := fs.String("evidence-kind", "", "process-gone, boot-changed, holder-stopped, or operator")
	detail := fs.String("evidence-detail", "", "evidence detail")
	producer := fs.String("producer", "", "actor identity (required)")
	subject := fs.String("subject", "", "opaque actor subject")
	reason := fs.String("reason", "", "why the lock was broken")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Break(ctx, kudu.BreakRequest{
		LeaseID:  *leaseID,
		Evidence: kudu.Evidence{Kind: *kind, Detail: *detail},
		By:       kudu.HolderInput{Producer: *producer, Subject: *subject},
		Reason:   *reason,
	})
	if err != nil {
		return fail(stderr, err)
	}
	if result.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", result.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "lock %s broken with %s evidence after %s\n",
		result.Lease.ID, *kind, time.Duration(result.HoldMillis)*time.Millisecond)
	return 0
}

func cmdShrink(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("shrink", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lease id")
	tokenFile := fs.String("token-file", "", "file holding the holder token")
	var resources stringList
	fs.Var(&resources, "resource", "resource to drop (repeatable)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Shrink(ctx, kudu.ShrinkRequest{LeaseID: *leaseID, Token: token, Resources: resources})
	if err != nil {
		return fail(stderr, err)
	}
	if result.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", result.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if result.Released {
		fmt.Fprintf(stdout, "lease %s released\n", *leaseID)
		return 0
	}
	fmt.Fprintf(stdout, "lease %s now holds %s\n", result.Lease.ID, strings.Join(grantResources(result.Lease.Resources), ", "))
	return 0
}

func cmdExpand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("expand", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lease id")
	tokenFile := fs.String("token-file", "", "file holding the holder token")
	var resources stringList
	fs.Var(&resources, "resource", "resource to add (repeatable)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Expand(ctx, kudu.ExpandRequest{LeaseID: *leaseID, Token: token, Resources: resources})
	if err != nil {
		return fail(stderr, err)
	}
	if result.HistoryError != "" {
		fmt.Fprintf(stderr, "kudu: warning: history append failed: %s\n", result.HistoryError)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if len(result.Added) == 0 {
		fmt.Fprintf(stdout, "lease %s already holds %s\n", result.Lease.ID, strings.Join(grantResources(result.Lease.Resources), ", "))
		return 0
	}
	fmt.Fprintf(stdout, "lease %s expanded\n", result.Lease.ID)
	fmt.Fprintf(stdout, "added: %s\n", strings.Join(result.Added, ", "))
	fmt.Fprintf(stdout, "now holds: %s\n", strings.Join(grantResources(result.Lease.Resources), ", "))
	fmt.Fprintf(stdout, "expires: %s\n", formatTime(result.Lease.ExpiresAt))
	return 0
}

func cmdVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("verify", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	leaseID := fs.String("lease", "", "lease id")
	var resources stringList
	fs.Var(&resources, "resource", "resource to require (repeatable)")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := client.Verify(ctx, kudu.VerifyRequest{LeaseID: *leaseID, Resources: resources})
	if err != nil {
		return fail(stderr, err)
	}
	if *jsonOut {
		if err := printJSON(stdout, result); err != nil {
			return fail(stderr, err)
		}
	} else if result.Verified {
		detail := ""
		if result.Suspect {
			detail = " (suspect: renew before writing)"
		}
		if len(resources) == 0 {
			fmt.Fprintf(stdout, "verified: lease %s is held%s\n", result.LeaseID, detail)
		} else {
			fmt.Fprintf(stdout, "verified: lease %s holds %s%s\n", result.LeaseID, strings.Join(resources, ", "), detail)
		}
	} else {
		fmt.Fprintf(stdout, "not verified: %s\n", result.Reason)
	}
	if !result.Verified {
		return 4
	}
	return 0
}

func cmdStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("status", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	var resources stringList
	fs.Var(&resources, "resource", "resource filter (repeatable)")
	leaseID := fs.String("lease", "", "lease filter")
	ticketID := fs.String("ticket", "", "queue ticket filter")
	recent := fs.Bool("recent", false, "include the recent transition window")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	status, err := client.Status(ctx, kudu.StatusRequest{Resources: resources, LeaseID: *leaseID, TicketID: *ticketID, IncludeRecent: *recent})
	if err != nil {
		return fail(stderr, err)
	}
	if *jsonOut {
		if err := printJSON(stdout, status); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if len(status.Leases) == 0 && len(status.Waiters) == 0 {
		fmt.Fprintln(stdout, "no leases held")
		return 0
	}
	if len(status.Leases) > 0 {
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "LEASE\tMODE\tRESOURCES\tPRODUCER\tSUBJECT\tHOST\tPID\tACQUIRED\tEXPIRES\tSUSPECT_AT\tSTATE")
		for _, lease := range status.Leases {
			state := "held"
			if lease.Expired {
				state = "expired"
			} else if lease.Suspect {
				state = "suspect"
			}
			mode := lease.Mode
			if mode == "" {
				mode = kudu.ModeLease
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
				lease.ID,
				mode,
				strings.Join(grantResources(lease.Resources), ","),
				lease.Holder.Producer,
				lease.Holder.Subject,
				lease.Holder.Process.Host,
				lease.Holder.Process.PID,
				formatTime(lease.AcquiredAt),
				formatTime(lease.ExpiresAt),
				formatTime(lease.SuspectAt),
				state,
			)
		}
		if err := tw.Flush(); err != nil {
			return fail(stderr, err)
		}
	}
	if len(status.Waiters) > 0 {
		if len(status.Leases) > 0 {
			fmt.Fprintln(stdout)
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "TICKET\tMODE\tPOSITION\tRESOURCES\tPRODUCER\tSUBJECT\tHOST\tPID\tENQUEUED\tEXPIRES\tSTATE")
		for _, ticket := range status.Waiters {
			state := "waiting"
			if ticket.Expired {
				state = "expired"
			}
			mode := ticket.Mode
			if mode == "" {
				mode = kudu.ModeLease
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n",
				ticket.ID,
				mode,
				ticket.Position,
				strings.Join(ticket.Resources, ","),
				ticket.Holder.Producer,
				ticket.Holder.Subject,
				ticket.Holder.Process.Host,
				ticket.Holder.Process.PID,
				formatTime(ticket.EnqueuedAt),
				formatTime(ticket.ExpiresAt),
				state,
			)
		}
		if err := tw.Flush(); err != nil {
			return fail(stderr, err)
		}
	}
	return 0
}

func parseDay(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	if day, err := time.Parse("2006-01-02", value); err == nil {
		return day.UTC(), nil
	}
	if stamp, err := time.Parse(time.RFC3339, value); err == nil {
		return stamp.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("%w: %q is not YYYY-MM-DD or RFC3339", kudu.ErrInvalidRequest, value)
}

func cmdHistory(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("history", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	dayText := fs.String("day", "", "UTC day (YYYY-MM-DD); defaults to today")
	sinceText := fs.String("since", "", "start day (YYYY-MM-DD)")
	untilText := fs.String("until", "", "end day (YYYY-MM-DD)")
	var resources stringList
	fs.Var(&resources, "resource", "resource filter (repeatable)")
	leaseID := fs.String("lease", "", "lease filter")
	ticketID := fs.String("ticket", "", "queue ticket filter")
	subject := fs.String("subject", "", "subject filter")
	limit := fs.Int("limit", 0, "return at most the most recent N rows")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	day, err := parseDay(*dayText)
	if err != nil {
		return fail(stderr, err)
	}
	since, err := parseDay(*sinceText)
	if err != nil {
		return fail(stderr, err)
	}
	until, err := parseDay(*untilText)
	if err != nil {
		return fail(stderr, err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	rows, err := client.History(ctx, kudu.HistoryRequest{
		Day:       day,
		Since:     since,
		Until:     until,
		Resources: resources,
		LeaseID:   *leaseID,
		TicketID:  *ticketID,
		Subject:   *subject,
		Limit:     *limit,
	})
	if err != nil && !errors.Is(err, kudu.ErrHistory) {
		return fail(stderr, err)
	}
	if *jsonOut {
		if rows == nil {
			rows = []kudu.Transition{}
		}
		if printErr := printJSON(stdout, rows); printErr != nil {
			return fail(stderr, printErr)
		}
	} else {
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "no transitions recorded")
		} else {
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SEQ\tTIME\tOP\tLEASE\tTICKET\tRESOURCES\tPRODUCER\tSUBJECT")
			for _, row := range rows {
				producer := ""
				subject := ""
				if row.Holder != nil {
					producer = row.Holder.Producer
					subject = row.Holder.Subject
				} else if row.By != nil {
					producer = row.By.Producer
					subject = row.By.Subject
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					row.Seq,
					formatTime(row.TS),
					row.Op,
					row.LeaseID,
					row.TicketID,
					strings.Join(row.Resources, ","),
					producer,
					subject,
				)
			}
			if err := tw.Flush(); err != nil {
				return fail(stderr, err)
			}
		}
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

func cmdExplain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("explain", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	if fs.NArg() != 1 {
		return fail(stderr, fmt.Errorf("%w: explain requires one lease id", kudu.ErrInvalidRequest))
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	explanation, err := client.Explain(ctx, fs.Arg(0))
	if err != nil && !errors.Is(err, kudu.ErrHistory) {
		return fail(stderr, err)
	}
	if *jsonOut {
		if printErr := printJSON(stdout, explanation); printErr != nil {
			return fail(stderr, printErr)
		}
	} else {
		fmt.Fprintf(stdout, "lease %s\n", explanation.LeaseID)
		if explanation.Lease == nil {
			fmt.Fprintln(stdout, "state: not currently held")
		} else {
			state := "held"
			if explanation.Lease.Expired {
				state = "expired"
			} else if explanation.Lease.Suspect {
				state = "suspect"
			}
			fmt.Fprintf(stdout, "state: %s\n", state)
			if explanation.Lease.Mode == kudu.ModeLock {
				fmt.Fprintf(stdout, "lock: heartbeat due %s, last seen %s\n",
					formatTime(explanation.Lease.SuspectAt), formatTime(explanation.Lease.LastSeenAt))
			}
			fmt.Fprintf(stdout, "holder: producer=%s subject=%s run=%s instance=%s\n",
				explanation.Lease.Holder.Producer,
				explanation.Lease.Holder.Subject,
				explanation.Lease.Holder.Run,
				explanation.Lease.Holder.Instance,
			)
			fmt.Fprintf(stdout, "process: host=%s pid=%d ppid=%d uid=%d gid=%d bootId=%s startTicks=%d\n",
				explanation.Lease.Holder.Process.Host,
				explanation.Lease.Holder.Process.PID,
				explanation.Lease.Holder.Process.PPID,
				explanation.Lease.Holder.Process.UID,
				explanation.Lease.Holder.Process.GID,
				explanation.Lease.Holder.Process.BootID,
				explanation.Lease.Holder.Process.StartTicks,
			)
			if explanation.Reclaim != nil {
				fmt.Fprintf(stdout, "reclaim: allowed=%v evidence=%s — %s\n",
					explanation.Reclaim.Allowed,
					strings.Join(explanation.Reclaim.Evidence, ","),
					explanation.Reclaim.Reason,
				)
			}
		}
		fmt.Fprintln(stdout, "transitions:")
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SEQ\tTIME\tOP\tRESOURCES\tREMAINING")
		for _, row := range explanation.Transitions {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n",
				row.Seq,
				formatTime(row.TS),
				row.Op,
				strings.Join(row.Resources, ","),
				strings.Join(row.Remaining, ","),
			)
		}
		if err := tw.Flush(); err != nil {
			return fail(stderr, err)
		}
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

func cmdDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("doctor", stderr)
	root := addRoot(fs)
	historyDir := addHistoryDir(fs)
	fix := fs.Bool("fix", false, "append recent transitions missing from history")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return exitCode(err)
	}
	client, err := openClient(*root, *historyDir)
	if err != nil {
		return fail(stderr, err)
	}
	report, err := client.Doctor(ctx, kudu.DoctorOptions{Fix: *fix})
	if err != nil {
		return fail(stderr, err)
	}
	if *jsonOut {
		if printErr := printJSON(stdout, report); printErr != nil {
			return fail(stderr, printErr)
		}
	} else {
		fmt.Fprintf(stdout, "state sequence: %d\n", report.StateSeq)
		fmt.Fprintf(stdout, "leases: %d (%d expired, %d suspect)\n", report.Leases, report.Expired, report.Suspect)
		fmt.Fprintf(stdout, "waiters: %d (%d expired)\n", report.Waiters, report.ExpiredWaiters)
		fmt.Fprintf(stdout, "history files: %d\n", len(report.History))
		if report.Fixed > 0 {
			fmt.Fprintf(stdout, "fixed: %d\n", report.Fixed)
		}
		if len(report.Missing) > 0 {
			fmt.Fprintf(stdout, "missing sequences: %v\n", report.Missing)
		}
		if report.OK {
			fmt.Fprintln(stdout, "OK")
		} else {
			for _, finding := range report.Findings {
				fmt.Fprintf(stdout, "finding: %s\n", finding)
			}
			if len(report.Findings) == 0 && len(report.Missing) > 0 {
				fmt.Fprintln(stdout, "run with --fix to append the missing rows")
			}
		}
	}
	if !report.OK {
		return 1
	}
	return 0
}
