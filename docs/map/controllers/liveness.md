+++
title = "Liveness"
summary = "Notes when a den ended: status.endedAt, and phase Lost if it couldn't say so itself"
kind = "code"
intent = "induced"
research = "done"
status = "done"
milestone = "m3"
refs = ["internal/server/ended.go", "internal/server/dens.go"]

[[needs]]
on = "/api/lease"
why = "What it watches"

+++

Clean and crashed ends are one thing seen in one place. den reports Exited
itself, but not when. A den that crashed can't report anything: its socket
closes while the phase is still Running, and dennet sets Lost. Either way
dennet sets `status.endedAt` to when it saw it. That can be late (dennet was
down), never early.

A Den is Lost once it has said Running for 5 seconds with no den listening
on its socket. The wait is there because a den that stops hangs up first
and then writes Exited, and because the spawner may already be starting
another den. Exited and Failed Dens, those being deleted and those of other
hosts are left alone. Writes name the resourceVersion they were decided on,
so they never replace a newer status from den.

If the den comes back, den's next status write restores the phase: a den
writes its whole status when it starts. dennet then removes `endedAt`. `den
upgrade` keeps dennet's connection open, and after a restart dennet dials
every den first, so neither shows Lost. This only reports: whether a den is
started again is up to the spawner, which treats Lost like Running.
