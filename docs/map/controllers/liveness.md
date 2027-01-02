+++
title = "Liveness"
summary = "Sets status.phase Lost when a Den's den socket closes without a final status"
kind = "code"
intent = "induced"
research = "done"
status = "done"
milestone = "m3"
refs = ["internal/server/dens.go"]

[[needs]]
on = "/api/lease"
why = "What it watches"

+++

A Den is Lost once it has said Running for 5 seconds with no den listening
on its socket. The wait is there because a den that stops hangs up first
and then writes Exited, and because the spawner may already be starting
another den. Exited and Failed Dens, those being deleted and those of other
hosts are left alone. The write names the resourceVersion it was decided
on, so it never replaces a newer status from den.

If the den comes back, den's next status write restores the phase: a den
writes its whole status when it starts. `den upgrade` keeps dennet's
connection open, and after a restart dennet dials every den first, so
neither shows Lost. This only reports: whether a den is started again is up
to the spawner, which treats Lost like Running.
