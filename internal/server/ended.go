package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	restclient "k8s.io/client-go/rest"

	denv1 "mkm.pub/dennet/pkg/apis/den/v1alpha1"
)

type endStep int

const (
	endNone   endStep = iota
	endStamp          // set status.endedAt to now
	endClear          // remove status.endedAt
	endDelete         // delete the Den
)

// nextEnd says what to do about the end of d's den. A den that ends cleanly
// reports phase Exited, but not when; one that crashed can't report at all,
// and markLost does it. Either way status.endedAt is when dennet saw it. Only
// Exited Dens are ever deleted, once spec.history.keepAfterExit has passed
// since, and never if it isn't set.
func nextEnd(d *denv1.Den, now time.Time) endStep {
	if d.Spec.HostName != "" {
		return endNone // its own dennet's
	}
	// A Den being deleted loses its time. If it is brought back, it gets a
	// new one, and isn't deleted again at once.
	if d.DeletionTimestamp == nil {
		switch d.Status.Phase {
		case denv1.DenExited, denv1.DenFailed, denv1.DenLost:
			if d.Status.EndedAt == nil {
				return endStamp
			}
			keep := d.Spec.History.KeepAfterExit
			if d.Status.Phase == denv1.DenExited && keep != nil && now.Sub(d.Status.EndedAt.Time) >= keep.Duration {
				return endDelete
			}
			return endNone
		}
	}
	if d.Status.EndedAt != nil {
		return endClear
	}
	return endNone
}

// applyEnd does step to d, only if d is still as it was read: a den's last
// status, its next den's first one, or a longer keepAfterExit wins, and
// brings another pass. Other failures are tried again on the next tick. The
// delete is an ordinary one, so the Den can be brought back (see runUndo).
func applyEnd(ctx context.Context, c *restclient.RESTClient, d *denv1.Den, step endStep, now time.Time) {
	var r *restclient.Request
	switch step {
	case endNone:
		return
	case endDelete:
		r = c.Delete().Body(&metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &d.UID, ResourceVersion: &d.ResourceVersion}})
	default:
		status := map[string]any{"endedAt": metav1.NewTime(now)}
		if step == endClear {
			status["endedAt"] = nil
		}
		body, _ := json.Marshal(map[string]any{
			"metadata": map[string]any{"uid": d.UID, "resourceVersion": d.ResourceVersion},
			"status":   status,
		})
		r = c.Patch(types.MergePatchType).SubResource("status").Body(body)
	}
	err := r.Namespace(d.Namespace).Resource("dens").Name(d.Name).Do(ctx).Error()
	if err != nil && ctx.Err() == nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		fmt.Fprintf(os.Stderr, "dennet: noting the end of Den %s/%s: %v\n", d.Namespace, d.Name, err)
	}
}
