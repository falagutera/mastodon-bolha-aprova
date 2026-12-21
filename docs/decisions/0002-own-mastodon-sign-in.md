# 0002. aprova's own Mastodon sign-in, not goweb auth

- Status: Accepted
- Date: 2026-12-21

## Context

The template's rule 4 is "sign-in is goweb's". goweb's Mastodon provider asks for the
`profile` scope, reads the role and revokes the token at once (`auth/mastodon.go`): the
session keeps who the person is and nothing else. aprova needs more than that. A moderator's
own instance token is what acts on an `auth: moderator` service (the last reviewer's token
approves at quorum, `actorFor`), and the same token re-reads the role every minute, so that
losing the role, or revoking aprova under the instance's authorized apps, ends the session and
every API token made from it (rules 6, 7 and 12 in AGENTS.md).

## Decision

aprova keeps its own OAuth sign-in (`core/auth.go`): PKCE, one callback, the instance in the
sealed state, the instance token sealed with AES-GCM in `sessions`, revoked by the sweep when
the last session using it ends. People sign in from the primary instance or a `sign_in`
entry; nobody has a local account.

## Consequences

aprova holds tokens that can act as moderators, so the sign-in code, the sweep and the role
check are aprova's to test and review (`TestSignInThroughASecondInstance`,
`TestLosingTheRoleEndsTheSession`...). goweb's sign-in fixes do not reach aprova by
themselves: read goweb's CHANGELOG for auth changes on each upgrade. Revisit if goweb's
Mastodon provider can keep the token (sealed, with a re-check hook): aprova would then move to it.
