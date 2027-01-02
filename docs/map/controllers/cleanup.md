+++
title = "Cleanup"
summary = "Deletes Exited Dens once history.keepAfterExit has passed, if it is set"
kind = "code"
intent = "induced"
research = "done"
status = "done"
milestone = "m5"
refs = ["internal/server/ended.go"]

[[needs]]
on = "/deps/den#status"
why = "It acts on phase Exited"

[[needs]]
on = "/controllers/liveness"
why = "It counts from status.endedAt"
+++

Only Exited Dens are deleted, never Lost ones, which dennet starts again.
An unset `history.keepAfterExit` means never, though den itself then goes
after its own default (24h): Dens stayed for good before this existed. The
delete names the resourceVersion it decided on, so a Den that changed
meanwhile stays.

The delete can be undone like any other (see the undo controller). A Den
being deleted loses `status.endedAt`. If it is brought back it gets a
new one, and is not deleted again at once.
