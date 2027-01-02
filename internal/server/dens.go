package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	restclient "k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"mkm.pub/dennet/internal/registry"
	denv1 "mkm.pub/dennet/pkg/apis/den/v1alpha1"
)

// denTerm is how long dennet leaves a Den it acted on before acting on it
// again: a den it just started takes a moment to open its socket.
const denTerm = 30 * time.Second

// lostGrace is how long a den's socket stays closed before its Den is Lost.
// A den that is stopping hangs up first and then takes up to a second to
// write its final status, and a den dennet starts in place of a crashed one
// takes a moment to open its socket. A var for tests.
var lostGrace = 5 * time.Second

// runDens runs dennet's den controller until ctx is cancelled:
//   - it starts a den (den apply -f <the Den's URL>) for every Den on this
//     host whose den isn't connected to leases, unless den is empty. den
//     reads its spec from dennet's socket, reports status there, and goes
//     into the background on its own.
//   - for a Den being deleted, it shuts its den down over the den's socket,
//     then removes the Den's finalizer.
//   - it sets status.phase to Lost on a Den that says Running but whose den
//     has been gone for lostGrace. Only den sets it back: each den writes
//     its whole status when it starts.
//   - it keeps status.endedAt, and deletes Exited Dens when their time is up
//     (see nextEnd).
//
// It connects to every den once before acting at all, so after a restart
// running dens are found, not started again.
func runDens(ctx context.Context, den, socket string, leases *registry.Leases) {
	denClient := localClient(socket, denv1.SchemeGroupVersion)
	dens := inform(denClient, "dens", &denv1.Den{})
	kick := kicker(dens)
	go dens.Run(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), dens.HasSynced) {
		return
	}

	spawned, stopping := map[types.UID]time.Time{}, map[types.UID]time.Time{}
	gone := map[types.UID]time.Time{} // since when Running dens aren't connected
	// Retry dens that weren't listening now and then.
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		now := time.Now()
		old := func(_ types.UID, t time.Time) bool { return now.Sub(t) >= denTerm }
		maps.DeleteFunc(spawned, old)
		maps.DeleteFunc(stopping, old)
		var all []*denv1.Den
		for _, obj := range dens.GetStore().List() {
			all = append(all, obj.(*denv1.Den))
		}
		leases.Sync(all)
		wasGone := gone
		gone = map[types.UID]time.Time{}
		var recheck <-chan time.Time
		for _, d := range all {
			if canBeLost(d, leases.Held(d)) {
				since, ok := wasGone[d.UID]
				if !ok {
					since = now
				}
				gone[d.UID] = since
				if now.Sub(since) >= lostGrace {
					markLost(ctx, denClient, d)
				} else {
					recheck = time.After(lostGrace)
				}
			}
			applyEnd(ctx, denClient, d, nextEnd(d, now), now)
			switch {
			case d.DeletionTimestamp != nil:
				// A Den that can still be brought back keeps its den.
				if _, ok := stopping[d.UID]; !ok && slices.Contains(d.Finalizers, denv1.DenFinalizer) &&
					!slices.Contains(d.Finalizers, denv1.UndoFinalizer) {
					stopping[d.UID] = now
					go func() {
						if stopDen(d) || !leases.Held(d) {
							release(ctx, denClient, "dens", d, denv1.DenFinalizer)
						}
					}()
				}
			case den != "":
				if _, ok := spawned[d.UID]; !ok && needsDen(d, leases.Held(d)) {
					spawned[d.UID] = now
					go startDen(den, socket, d.Namespace, d.Name)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-leases.Kick:
		case <-recheck:
		case <-tick.C:
		}
	}
}

// localClient is a client for group version gv on dennet's own socket.
func localClient(socket string, gv schema.GroupVersion) *restclient.RESTClient {
	c, err := restclient.RESTClientFor(&restclient.Config{
		Host:    "http://dennet",
		APIPath: "/apis",
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		ContentConfig: restclient.ContentConfig{GroupVersion: &gv, NegotiatedSerializer: Codecs.WithoutConversion()},
	})
	if err != nil {
		panic(err) // only for a bad config, which is fixed above
	}
	return c
}

// inform watches resource in all namespaces. Those of Hosts are not
// forwarded (see remote), so these are this host's objects only.
func inform(c *restclient.RESTClient, resource string, obj runtime.Object) cache.SharedIndexInformer {
	return cache.NewSharedIndexInformer(cache.NewListWatchFromClient(c, resource, "", fields.Everything()), obj, 0, cache.Indexers{})
}

// kicker returns a channel that gets a value after any change to the
// informers' objects; changes that come close together share one.
func kicker(informers ...cache.SharedIndexInformer) <-chan struct{} {
	kick := make(chan struct{}, 1)
	poke := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	for _, i := range informers {
		i.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { poke() },
			UpdateFunc: func(any, any) { poke() },
			DeleteFunc: func(any) { poke() },
		})
	}
	return kick
}

// needsDen says whether d should get a den: it hasn't finished or isn't
// going away, and its den isn't connected (held).
func needsDen(d *denv1.Den, held bool) bool {
	// ponytail: a non-empty spec.hostName is never this host; Hosts' dens
	// live in their namespaces and are their own dennet's to start.
	if d.DeletionTimestamp != nil || d.Spec.HostName != "" {
		return false
	}
	switch d.Status.Phase {
	case denv1.DenExited, denv1.DenFailed:
		return false
	}
	return !held
}

// canBeLost says whether d is Lost if this lasts: its den says it is running
// on this host, but isn't connected (held). A den that reported Exited or
// Failed isn't lost, nor is one that never reported anything.
func canBeLost(d *denv1.Den, held bool) bool {
	if held || d.Status.Phase != denv1.DenRunning || d.DeletionTimestamp != nil || d.Spec.HostName != "" {
		return false
	}
	// dennet can't dial a den that reports here from another machine.
	host, _ := os.Hostname()
	return d.Status.Host == "" || d.Status.Host == host
}

// markLost sets d's status.phase to Lost and status.endedAt to now, unless
// its den may still be there or anything about d changed since it was read,
// such as a last status from its den or the first one from a new den. Then
// the next round decides.
func markLost(ctx context.Context, c *restclient.RESTClient, d *denv1.Den) {
	conn, err := net.DialTimeout("unix", registry.DenSocket(d), time.Second)
	if err == nil {
		conn.Close()
		return
	}
	// Other errors (a timeout, a full backlog) can come from a den that hangs.
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return
	}
	patch, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": d.UID, "resourceVersion": d.ResourceVersion},
		"status":   map[string]any{"phase": denv1.DenLost, "endedAt": metav1.Now()},
	})
	err = c.Patch(types.MergePatchType).Namespace(d.Namespace).Resource("dens").Name(d.Name).SubResource("status").Body(patch).Do(ctx).Error()
	switch {
	case err == nil:
		fmt.Fprintf(os.Stderr, "dennet: den for %s/%s is gone without a final status: Lost\n", d.Namespace, d.Name)
	case !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) && ctx.Err() == nil:
		fmt.Fprintf(os.Stderr, "dennet: marking den %s/%s Lost: %v\n", d.Namespace, d.Name, err)
	}
}

// startDen runs den apply, which returns once den is in the background. A
// den that is still running for this Den refuses to start a second one.
func startDen(den, socket, ns, name string) {
	url := fmt.Sprintf("http://dennet/apis/%s/namespaces/%s/dens/%s", denv1.SchemeGroupVersion, ns, name)
	out, err := exec.Command(den, "apply", "-f", url, "--unix-socket", socket).CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dennet: starting den for %s/%s: %v: %s\n", ns, name, err, strings.TrimSpace(string(out)))
		return
	}
	fmt.Fprintf(os.Stderr, "dennet: started den for %s/%s on %s\n", ns, name, strings.TrimSpace(string(out)))
}

// stopDen asks d's den to shut down, as den delete does, and says whether it
// is gone. den stops the program (SIGHUP, then SIGKILL after 5 s), writes a
// final status and exits, which closes the connection. No den listening
// counts as gone.
func stopDen(d *denv1.Den) bool {
	conn, err := net.Dial("unix", registry.DenSocket(d))
	if err != nil {
		return true
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	// den's control socket frame: u32 length, u8 type 11 (shutdown).
	if _, err = conn.Write([]byte{1, 0, 0, 0, 11}); err == nil {
		_, err = io.Copy(io.Discard, conn)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "dennet: stopping den for %s/%s: %v\n", d.Namespace, d.Name, err)
		return false
	}
	return true
}

// release removes finalizer from obj, a resource being deleted. The patch
// tests that the finalizer is still where obj had it and that obj is still
// being deleted (not brought back since), so other changes (den's final
// status) don't get in the way.
func release(ctx context.Context, c *restclient.RESTClient, resource string, obj metav1.Object, finalizer string) {
	at := fmt.Sprintf("/metadata/finalizers/%d", slices.Index(obj.GetFinalizers(), finalizer))
	patch, _ := json.Marshal([]map[string]string{
		{"op": "test", "path": "/metadata/deletionTimestamp", "value": obj.GetDeletionTimestamp().UTC().Format(time.RFC3339)},
		{"op": "test", "path": at, "value": finalizer},
		{"op": "remove", "path": at},
	})
	err := c.Patch(types.JSONPatchType).Namespace(obj.GetNamespace()).Resource(resource).Name(obj.GetName()).Body(patch).Do(ctx).Error()
	if err != nil && !apierrors.IsNotFound(err) {
		fmt.Fprintf(os.Stderr, "dennet: releasing %s %s/%s: %v\n", resource, obj.GetNamespace(), obj.GetName(), err)
	}
}
