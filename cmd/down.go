package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hawkbawk/usher/internal/adapter"
	"github.com/hawkbawk/usher/internal/api"
	"github.com/hawkbawk/usher/internal/prompt"
	"github.com/hawkbawk/usher/internal/route"
)

func newDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down [<hostname>...]",
		Short: "Remove one or more hostnames' routes",
		Long: `Remove one or more hostnames' routes.

Run it with no arguments to pick the hostnames to remove from a list.

Only those hostnames go away. Other hostnames pointing at the same machine keep
working, and the machine itself is left alone.`,
		Example: `  usher down
  usher down web
  usher down web api admin`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return downInteractive(cmd)
			}

			hostnames, err := parseHostnames(args)
			if err != nil {
				return err
			}
			cfg, client, err := load()
			if err != nil {
				return err
			}
			defer client.Close()

			return removeRoutes(cmd, client, cfg.Domain, hostnames)
		},
	}
}

// machinePortStillRouted reports whether another hostname still points at the
// same machine port, in which case its published host port has to stay.
func machinePortStillRouted(client *api.Client, r route.Route) (bool, error) {
	routes, err := client.List()
	if err != nil {
		return false, err
	}
	for _, other := range routes {
		if other.SameMachine(r) {
			return true, nil
		}
	}
	return false, nil
}

// downInteractive lists every route and removes the ones the user ticks.
func downInteractive(cmd *cobra.Command) error {
	cfg, client, err := load()
	if err != nil {
		return err
	}
	defer client.Close()

	routes, err := client.List()
	if err != nil {
		return err
	}
	if len(routes) == 0 {
		fmt.Println("(nothing routed)")
		return nil
	}

	hosts, err := prompt.SelectRoutes(cmd.Context(), routes, cfg.Domain)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return nil
	}

	return removeRoutes(cmd, client, cfg.Domain, hosts)
}

// removeRoutes drops the routes from the daemon in one call, then detaches
// each from its machine. It's shared by the argument and interactive forms of
// `down`. Hostnames with no route are reported but don't stop the rest.
func removeRoutes(cmd *cobra.Command, client *api.Client, domain string, hosts []string) error {
	for _, h := range hosts {
		fmt.Printf("Removing https://%s.%s\n", h, domain)
	}
	removed, err := client.RemoveMany(hosts)
	if err != nil {
		return err
	}
	var errs []error
	gone := map[string]bool{}
	for _, r := range removed {
		gone[r.Host] = true
	}
	for _, h := range hosts {
		if !gone[h] {
			errs = append(errs, fmt.Errorf("no route named %q (see `usher urls`)", h))
		}
	}
	// Detach after the whole batch is gone, so a host port shared by routes in
	// the same batch is released rather than judged "still used" by a sibling.
	// A failure doesn't stop the rest from being cleaned up.
	for _, r := range removed {
		if err := detachRoute(cmd, client, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Host, err))
		}
	}
	return errors.Join(errs...)
}

// detachRoute tells the route's adapter it's gone, keeping the published host
// port if another route still shares it.
func detachRoute(cmd *cobra.Command, client *api.Client, r route.Route) error {
	a, err := adapter.For(r.Adapter)
	if err != nil {
		return err
	}
	stillUsed, err := machinePortStillRouted(client, r)
	if err != nil {
		return err
	}
	return a.Detach(cmd.Context(), r, stillUsed)
}
