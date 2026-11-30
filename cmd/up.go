package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hawkbawk/usher/internal/adapter"
	"github.com/hawkbawk/usher/internal/prompt"
	"github.com/hawkbawk/usher/internal/route"
)

func newUpCmd() *cobra.Command {
	var (
		adapterName string
		machine     string
		portText    string
		barePath    string
	)

	cmd := &cobra.Command{
		Use:     "up [-m <machine> -p <port> | -b <ip>:<port>] <hostname>...",
		Aliases: []string{"add"},
		Short:   "Route one or more hostnames to a machine",
		Long: `Route https://<hostname>.<domain> to a port on a machine.

Run it with no arguments to be prompted for everything instead.

Name the target with --machine and --port, or with --bare-path for a plain
<ip>:<port> address. Every positional argument is a hostname.

The adapter decides what a machine name means and how usher reaches it:

  sbx     a Docker Sandbox microVM, reached through a published host port
  orb     an OrbStack VM, reached by name at <machine>.orb.local
  docker  a running container, reached through a port it already publishes

With --bare-path there's no adapter at all; the proxy points straight at that
address.

usher never creates a machine. The machine has to be running already.

A machine can have as many hostnames as you like, all pointing at it at once.`,
		Example: `  usher up
  usher up -m canvas-lms -p 3000 -a orb canvas
  usher up -m my-sandbox -p 3000 lti
  usher up -m postgres-container -p 5432 -a docker db
  usher up -m canvas-lms -p 3000 -a orb web api admin
  usher up -b 10.0.0.5:8080 legacy`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && !cmd.Flags().Changed("machine") &&
				!cmd.Flags().Changed("port") && !cmd.Flags().Changed("bare-path") {
				return nil
			}
			return cobra.MinimumNArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				ans, err := prompt.Run(cmd.Context(), adapter.Listers())
				if err != nil {
					return err
				}
				return addRoute(cmd.Context(), ans.Adapter.Kind(), ans.Machine, ans.Port, ans.Hostnames...)
			}

			kind, machine, port, err := parseTarget(machine, portText, barePath, adapterName, cmd.Flags().Changed("adapter"))
			if err != nil {
				return err
			}
			hostnames, err := parseHostnames(args)
			if err != nil {
				return err
			}

			return addRoute(cmd.Context(), kind, machine, port, hostnames...)
		},
	}

	cmd.Flags().StringVarP(&adapterName, "adapter", "a", string(route.Sbx),
		"how to reach the machine: sbx, orb, or docker")
	cmd.Flags().StringVarP(&machine, "machine", "m", "", "the machine to route to")
	cmd.Flags().StringVarP(&portText, "port", "p", "", "the port inside the machine")
	cmd.Flags().StringVarP(&barePath, "bare-path", "b", "", "a bare <ip>:<port> to route to instead of a machine")
	return cmd
}

// parseTarget turns the target flags into an adapter, a machine, and a port.
// Either --machine and --port are given, or --bare-path is, never both.
func parseTarget(machine, portText, barePath, adapterName string, adapterSet bool) (kind route.Adapter, m string, port int, err error) {
	if barePath != "" {
		if machine != "" || portText != "" {
			return "", "", 0, fmt.Errorf("--bare-path can't be combined with --machine or --port")
		}
		if adapterSet {
			return "", "", 0, fmt.Errorf("--adapter does not apply to a --bare-path route")
		}
		ip, p, ok := adapter.ParseStatic(barePath)
		if !ok {
			return "", "", 0, fmt.Errorf("%q is not an <ip>:<port> address", barePath)
		}
		return route.Static, ip, p, nil
	}

	if machine == "" || portText == "" {
		return "", "", 0, fmt.Errorf("give --machine and --port, or --bare-path")
	}
	kind, err = route.ParseAdapter(adapterName)
	if err != nil {
		return "", "", 0, err
	}
	port, err = route.ParsePort(portText)
	if err != nil {
		return "", "", 0, err
	}
	return kind, machine, port, nil
}

// parseHostnames sanitizes each argument into a DNS label, dropping repeats.
// It errors if any argument doesn't reduce to a usable label.
func parseHostnames(args []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, a := range args {
		h, err := sanitizeHostname(a)
		if err != nil {
			return nil, err
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out, nil
}

// sanitizeHostname collapses user input into the single DNS label the wildcard
// cert covers.
func sanitizeHostname(s string) (string, error) {
	h := route.Sanitize(s)
	if h == "" {
		return "", fmt.Errorf("%q does not reduce to a usable hostname", s)
	}
	return h, nil
}

// addRoute attaches to a machine, reserves the routes with the daemon in one
// call, and publishes them. It's shared by `up` and the interactive `add`.
func addRoute(ctx context.Context, kind route.Adapter, machine string, port int, hostnames ...string) error {
	cfg, client, err := load()
	if err != nil {
		return err
	}
	defer client.Close()

	a, err := adapter.For(kind)
	if err != nil {
		return err
	}

	base, err := a.Attach(ctx, machine, port)
	if err != nil {
		return err
	}
	reqs := make([]route.Route, 0, len(hostnames))
	for _, h := range hostnames {
		r := base
		r.Host = h
		reqs = append(reqs, r)
	}

	// Reserve the routes first: the sbx adapter can't publish until the
	// daemon has told it which host port to use.
	stored, err := client.UpsertMany(reqs)
	if err != nil {
		return err
	}

	var errs []error
	var failed []string
	for _, r := range stored {
		if err := a.Publish(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Host, err))
			failed = append(failed, r.Host)
			continue
		}
		fmt.Printf("https://%s.%s -> %s\n", r.Host, cfg.Domain, r.Upstream)
	}
	if len(failed) > 0 {
		// Never leave a route pointing at something unreachable.
		if _, rmErr := client.RemoveMany(failed); rmErr != nil {
			errs = append(errs, fmt.Errorf("rolling back the failed routes: %w", rmErr))
		}
	}
	return errors.Join(errs...)
}
