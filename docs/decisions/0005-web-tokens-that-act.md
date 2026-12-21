# 0005. Web tokens that can act (requests:act)

- Status: Accepted
- Date: 2026-12-21

## Context

goweb decision 0014 lets people make their own tokens on `/api-docs`, read only; a write scope
needs `AllowWrite` and a record in the app saying why. The template's rule 7 says the same.
aprova's API exists so a moderator's scripts and agents can do what that moderator does on the
panel: vote, decide, escalate, ask, answer and comment. A token that only reads would leave the
queue work in the browser.

## Decision

A token made on `/api-docs` always reads; `requests:act` is an opt-in box. Every API route other
than GET needs it, decided by the method so a new route can't forget it
(`TestEveryWriteRouteNeedsTheActScope`). A token is a session of its owner: the same role,
re-checked on the instance every minute, the same `policy.go` and `act` as the pages, and it
ends when the role is lost or aprova is revoked on the instance. It lasts 1, 7 or 30 days, at
most 10 live per person, and every action through it is marked `via` in the log.

## Consequences

A leaked token with `requests:act` can vote and decide as its owner until it expires or is
revoked, so the page says to pick the shortest lifetime and the box is off by default.
Revisit if aprova gains scopes per action (say, vote but not decide) or service tokens that
belong to no person.
