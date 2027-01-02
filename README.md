# dennet

dennet is one Go binary that serves a Kubernetes-style API for den
sessions. It defines `Den` in
`den.mkm.pub/v1alpha1`, and also serves `coordination.k8s.io/v1` `Lease`,
one for each Den whose den is running. Leases are read-only: dennet keeps a
connection open to each den's control socket, and a Den has a Lease while
that connection is open. `kubectl` and client-go work with it
unchanged.

It also serves `v1` `Namespace`. The `default` namespace always exists, and
creating any object in a namespace creates that namespace if needed. Deleting a
namespace does not delete the objects in it.

`dens/log` is a subresource that returns the same text as `den logs`: the
scrollback and the screen (`?color=true` keeps colors). dennet gets it from the
den's control socket. That is the path in `status.socket`, or, if that is
empty, the path den itself uses for that namespace and name on this host.
`dennet logs NAME [--color]` reads it.

## Run

```sh
go install mkm.pub/dennet@latest
dennet server run
dennet get dens
```

`dennet` is also a full kubectl: every kubectl command works, and it talks to
the server over the Unix socket, so it needs no kubeconfig, token or TLS. It
ignores `~/.kube/config` and `$KUBECONFIG`.

Stock `kubectl` works too, over TLS, if you ask for a TCP port:

```sh
dennet server run --tcp=127.0.0.1:0
KUBECONFIG=~/.local/state/dennet/kubeconfig kubectl get dens
```

dennet listens on:

- A Unix socket (mode 0600, no token needed). dens and local clients use it.
  It is `$XDG_RUNTIME_DIR/dennet/dennet.sock`, or
  `~/.local/state/dennet/dennet.sock` when `XDG_RUNTIME_DIR` is not set
  (as on macOS).
- A TLS port, only with `--tcp` (`127.0.0.1:0` picks a free port). It needs
  the token in `~/.local/state/dennet/token`. dennet writes a matching
  kubeconfig on every start.

The token, certificate and kubeconfig live in `$XDG_STATE_HOME/dennet`
(default `~/.local/state/dennet`). Use `--state-dir` and `--socket` to change
where they go; the client commands take the same flags.

## Starting and stopping dens

dennet starts a den for every Den that has none: when the Den is created,
and again whenever the den's socket closes (den exited, was killed, or the
machine rebooted). It runs

```sh
den apply -f http://dennet/apis/den.mkm.pub/v1alpha1/namespaces/NS/dens/NAME --unix-socket <dennet socket>
```

so den reads its spec from dennet, reports its status there, and goes into the background on its own. den is found on `PATH`;
`--den PATH` names another binary, and `--den=` starts none. Dens in phase
`Exited` or `Failed`, being deleted, or with a `spec.hostName` are left
alone. After dennet restarts, it connects to every den's socket before it
starts any den or answers any Lease read, so dens that kept running are
found, not started again; den also refuses to start a second time for the
same Den.

dennet sends nothing on these connections, and den only counts a client
once it attaches, so they don't change terminal sizes or attached counts.
Two things this doesn't catch: a hung den whose socket is still open counts
as alive, and dens on other machines are their own dennet's (dennet only
connects to dens on this host).

Deleting a Den stops its den, once it can no longer be brought back (see
Undoing deletes). Every Den gets the finalizer `den.mkm.pub/den`,
so it stays while dennet asks the den to shut down over the den's socket,
as `den delete` does: den stops the program (SIGHUP, then SIGKILL after
5 s), writes a final status and exits. Then dennet removes the finalizer. A Den
whose den isn't running goes right away; one whose den doesn't stop goes
once its socket closes. This works with
`--den=` too.

## When a den ends

dennet notes in a Den's status how its den ended:

- The program exited, or the den was told to stop: den reports phase
  `Exited` itself.
- The den crashed, was killed, or the machine rebooted: it can't report
  anything, so when its socket has been closed for 5 seconds and the phase is
  still `Running`, dennet sets phase `Lost`. The den dennet starts in its
  place normally reports `Running` before that, so `Lost` mostly shows when
  that fails or with `--den=`. A den that comes back sets `Running` again.

In both cases dennet sets `status.endedAt` to when it saw that, and removes
it once the den runs again.

If an `Exited` Den sets `spec.history.keepAfterExit`, dennet deletes it that
long after `status.endedAt`, give or take a few seconds. Dens that don't set
it are never deleted by dennet, and neither are `Lost` ones. This is an
ordinary delete, so the Den can be brought back for `--undo-grace`, and then
gets its whole `keepAfterExit` again. Dens that had already exited when
dennet was upgraded to a version that does this count from the upgrade.

## Undoing deletes

Deleting a Space, Surface or Den doesn't remove it at once: it stays, with
a `deletionTimestamp`, for `--undo-grace` (1 minute by default), held by
the finalizer `den.mkm.pub/undo`. Clients hide such objects. Creating one
again with the same name in that time brings it back in place: same uid,
same status, and for a Den the same den, which is not stopped until the
time is up. Delete with `gracePeriodSeconds=0` to skip the wait:

```sh
dennet delete den NAME --grace-period=0 --force
```

The annotation `den.mkm.pub/undo-grace` sets the wait for one object, as a
duration that replaces `--undo-grace`. `0s` (or just `0`) means no wait. It works when set
before deleting or while the object waits:

```sh
dennet annotate den NAME den.mkm.pub/undo-grace=0s
```

## Archiving Spaces

Setting `spec.archived: true` on a Space stops everything in it, while the
Space stays listed:

```sh
dennet patch space NAME --type=merge -p '{"spec":{"archived":true}}'
```

dennet deletes the Space's Surfaces and the Dens they point at (which stops
their dens), and sets `spec.archived` on every Space under it. Once no
Surface is left it sets `status.archivedAt`. Only dennet writes status, on
`spaces/status`. Setting `spec.archived` back to `false` reopens the Space
and clears `status.archivedAt`; the Spaces under it stay archived.

## Extensions and UI surfaces

An `Extension` is a long-running program, such as ccwt, that shows its own
UI in dense. It listens on a Unix socket and names it in `spec.endpoint`.
Its UI goes in `Surface`s of kind `ui`, with `spec.ui.extension` naming
the Extension. Each is a tab like any other: ordered, glued beside a
terminal, closed (deleted).

What is in them never goes through dennet: dense connects to the endpoint
and speaks A2UI 1.0 there, one JSON message per line. The A2UI `surfaceId`
is the Surface's name.

Any Surface, of any kind, can go in a box instead of the tabs, with
`spec.placement` set to the box's name, a DNS label such as `details`. A
box is a slot in the client's window that shows the selected Space's
Surfaces placed there; dense's are under the Space tree. Where a box goes
and how big it is is up to each client, which gives a box to every name a
Surface uses, set up or not. `spec.order` orders a Space's Surfaces in a
box. One in a box can't be glued beside another.

dennet keeps a connection open to each Extension's endpoint and sends
nothing on it. `status.phase` is `Connected` while it is open and
`Disconnected` once it closes; `status.since` says since when. An Extension
`Disconnected` for 10 minutes is deleted, and so are the Surfaces whose
ownerReference names an Extension that is gone. Only dennet writes status, on `extensions/status`.

`examples/a2ui-demo` is a small Extension to start from:

```sh
go run ./examples/a2ui-demo --space NAME
```

Ctrl-C deletes its Extension, and with it its Surfaces; with `--keep` they
stay, greyed in dense, for the next run to take over.

## Remote hosts

A `Host` is another machine running dennet. Its objects show up here in the
namespace with the Host's name; on that machine they are in `default`.

```sh
dennet apply -f - <<EOF
apiVersion: den.mkm.pub/v1alpha1
kind: Host
metadata: {name: box}
spec:
  ssh: me@box.example  # anything ssh accepts, e.g. an alias from ~/.ssh/config
  # socketPath: /run/user/1000/dennet/dennet.sock  # optional, found by default
  # denPath: /home/me/bin/den  # optional, for clients that run den there
EOF
dennet get dens -n box
```

dennet runs `ssh -W <socket> <spec.ssh>`, so ssh forwards to the dennet socket
on that machine; dennet need not be on its PATH. Without `spec.socketPath`, a
shell there finds the socket first: `$XDG_RUNTIME_DIR/dennet/dennet.sock`, else
`$XDG_STATE_HOME/dennet/dennet.sock` (`~/.local/state/dennet/dennet.sock`).
One ssh carries every request for the Host. ssh runs in batch mode, so it
needs a key or an agent, not a password, and sshd must allow stream local
forwarding (the default).

A request in namespace `box` is sent there with `default` in its place, and
`metadata.namespace` is changed back to `box` in the answer. Nothing is
copied, so while the Host can't be reached its namespace answers 502.
`-A` lists only this machine's objects. Creating a Host also creates its
namespace here, owned by the Host, so `dennet get ns` shows it. Deleting
the Host deletes that namespace, unless it existed before the Host.

## Storage

dennet runs etcd inside its own process. Objects are kept in
`<state-dir>/etcd`, so they are still there after dennet restarts. To start
from nothing, stop dennet and delete that directory.

This etcd listens only on the Unix socket `<state-dir>/etcd.sock`. The state
dir has mode 0700, so only your user can reach it.

Old versions are compacted every 5 minutes. A watch that resumes from a
`resourceVersion` older than that gets `410 Gone` and has to list again.

## Develop

```sh
go generate ./...   # deepcopy and OpenAPI code
go test ./...
```

`docs/map/` is a [todography](https://github.com/mkmik/todography) map of
dennet's parts: what each does, how far along it is, and what it needs.
`todography next --all` lists the work that's left; `todography open` draws
the map. Change the map in the same commit as the code, and run
`todography lint` before committing.
