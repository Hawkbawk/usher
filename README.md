# usher

It shows every request to the right door. usher gives anything running locally a real hostname behind a publicly trusted HTTPS certificate.

```
usher up -m canvas-lms -p 3000 -a orb canvas
# -> https://canvas.sbx.example.dedyn.io
```

## Why

Everything you run locally ends up behind an ugly `localhost:31847` URL, with no way for two of those things to reach each other over verifiable HTTPS. Canvas cares a lot about the hostname it's reached at, and LTI wants real TLS, so ports aren't good enough.

usher runs a DNS server and a Caddy proxy that together make anything reachable at `https://<hostname>.<domain>`. The wildcard cert comes from Let's Encrypt through a DNS-01 challenge against deSEC or DuckDNS, so it's publicly trusted. That means there's no CA to install anywhere, and calls between your machines verify without disabling TLS checks.

usher never creates or manages the machines themselves. It only adds names on top of ones that are already running.

## How it fits together

```
browser / another machine
        |
        v  DNS: *.<domain> -> 192.168.255.253
   usher daemon (root launchd job)
     |-- DNS server on 127.0.0.1:19353 and the loopback alias
     |-- Caddy on 192.168.255.253:443, wildcard cert via DNS-01 (deSEC or DuckDNS)
     `-- unix socket API at <stateDir>/usher.sock
              ^
              |  route add / remove
        usher CLI (no sudo)
              |
              `-- adapters: sbx, orbctl, the Docker API
```

## Adapters

| Adapter | A machine name means | How usher reaches it |
| --- | --- | --- |
| `sbx` | a Docker Sandbox microVM | publishes a host port with `sbx ports`, proxies to `127.0.0.1:<hostPort>` |
| `orb` | an OrbStack VM | proxies to `<machine>.orb.local:<port>` |
| `docker` | a running container | reuses a port the container already publishes |
| — | an `<ip>:<port>` you gave directly | proxies straight there |

The orb adapter deliberately proxies to the `.orb.local` *name* rather than an address, so Caddy re-resolves on every dial and a route survives the VM restarting on a different IP. (`orbctl info` reports an `ip4` on OrbStack's internal bridge, which isn't reachable from the host at all — don't use it.)

The docker adapter is reuse-only. Docker can't add a port binding to a running container, so if the port isn't published yet, usher tells you to re-run the container with `-p` rather than silently recreating it and losing its anonymous volumes.

## Commands

| Command | What it does |
| --- | --- |
| `usher up -m <machine> -p <port> [-a sbx\|orb\|docker] <hostname>...` | Routes one or more hostnames to a port on a running machine. |
| `usher up -b <ip>:<port> <hostname>...` | Routes one or more hostnames straight to an address. |
| `usher down [<hostname>...]` | Removes one or more hostnames' routes. With no arguments, pick them from a list. |
| `usher urls` | Lists every route and where it points. |
| `usher daemon` | Runs the DNS server and proxy in the foreground. This is the launchd job. |
| `usher daemon config` | Prints the Caddyfile the daemon would generate. Handy for debugging. |
| `usher daemon install` / `uninstall` | Sets up the config, state dirs, resolver, and launchd job without nix. |

A machine can have as many hostnames as you like, all at once. `usher down` only ever removes the one hostname you named; the machine and every other route pointing at it keep working.

Hostnames are sanitized into a single DNS label, because the wildcard cert covers `*.<domain>` and nothing deeper. So `feature/lti-fix` becomes `feature-lti-fix`, and `canvas.foo.<domain>` would not work. Machine names are left alone, since container and VM names legitimately contain characters a DNS label can't.

Host ports (for `sbx`) are derived from the hostname rather than left ephemeral, and a hostname keeps its port forever once assigned. That way a route stays correct across machine restarts. Routes pointing at the same port on the same machine share one published host port.

## Kits

`kits/usher-networking` is a Docker Sandbox [mixin kit](https://docs.docker.com/ai/sandboxes/customize/kit-reference/) that tells the agent inside a sandbox how usher routing works: bind to `0.0.0.0` rather than loopback, since the host port forward reaches the sandbox's network interface, not its loopback. Reference it locally in your sandbox config:

```json
{"kits": ["https://raw.githubusercontent.com/hawkbawk/usher/main/kits/usher-networking", ...]}
```

or point `--kit` at it directly on `sbx create`.

## Installing it

Add the flake as an input:

```nix
{
  inputs.usher.url = "github:hawkbawk/usher";
}
```

The daemon needs root — it binds 443, adds the loopback alias, and writes `/etc/resolver` — so it's a nix-darwin module, not a home-manager one. The CLI is the home-manager half.

```nix
# darwin-configuration.nix
{
  imports = [ inputs.usher.darwinModules.usher ];

  services.usher = {
    enable = true;
    domain = "sbx.example.dedyn.io";
    provider = "desec"; # or "duckdns"
    acmeEmail = "you@example.com";
    tokenFile = config.sops.secrets.desec_token.path;
  };
}
```

```nix
# home.nix
{
  imports = [ inputs.usher.homeModules.usher ];
  programs.usher.enable = true;
}
```

Not using nix? `sudo usher daemon install --domain <domain> --token-file <path> [--provider desec|duckdns]` does the same setup by hand, and `sudo usher daemon uninstall --purge` undoes it.

You need a zone at one of the supported DNS providers, set with `provider`:

- **deSEC** (`desec`, the default). The free tier at [desec.io](https://desec.io) gives you `<name>.dedyn.io` with full API access, which is all this needs. deSEC no longer takes new signups, so this only works if you already have an account.
- **DuckDNS** (`duckdns`). A free `<name>.duckdns.org` from [duckdns.org](https://www.duckdns.org). Set `domain` to that full name, and routes become `<hostname>.<name>.duckdns.org`. Use the account token from the DuckDNS dashboard.

Put the API token wherever `tokenFile` points.

## Configuration

The nix-darwin module writes `/etc/usher/config.json`, which both halves read. Set `$USHER_CONFIG` to point somewhere else if you're not using the module.

| Option | Default | Notes |
| --- | --- | --- |
| `domain` | — | Required. Must be a zone you control at `provider`. For `duckdns`, it must end in `.duckdns.org`. |
| `provider` | `desec` | DNS host for the DNS-01 challenge: `desec` or `duckdns`. |
| `listenAddress` | `192.168.255.253` | Not `.254`, which OrbStack uses. |
| `dnsPort` | `19353` | Not 53, and not 19321, which OrbStack's resolver owns. |
| `stateDir` | `/usr/local/var/usher` | Route table, certs, logs, and the socket. |
| `portRange.from` / `.to` | `30000` / `39999` | Host ports handed out to sandboxes. |
| `acmeEmail` | `""` | Optional, for expiry notices. |
| `tokenFile` | `/run/secrets/<provider>_token` | API token for `provider`. Defaults to where sops-nix puts it. |

## Notes on macOS

OrbStack already holds `*:443`, which is why Caddy binds a specific alias instead of the wildcard. macOS lets a specific-address bind coexist with an existing wildcard bind, so OrbStack's own `.orb.local` routing keeps working.

The loopback alias doesn't survive a reboot and nothing else re-adds it, so the daemon creates it on every start and waits for the kernel to finish attaching it before binding anything.

`.orb.local` names resolve over mDNS, not unicast DNS, so `dig` won't find them but `dscacheutil` and Go's default resolver will. Go on darwin always routes `.local` lookups through the system resolver, which is why the orb adapter works without any `/etc/resolver` entry.

## Developing

```
nix develop      # go, gopls, staticcheck, nixfmt
go test ./...
nix build .#usher
```
