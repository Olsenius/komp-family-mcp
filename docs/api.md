# Komp family API

Komp has no public API. This file records what komp-family-mcp relies on. It was
reverse-engineered from the Android app `com.noisolation.ev1.release` **v2.20.0
(build 632)**, a React Native app whose logic lives in `assets/index.android.bundle`
(Hermes bytecode, version 98), decompiled with `hermes-dec`.

Status: **statically derived**, partly confirmed. On 2026-12-29 the read-only live test
(`task komp:live` in mcp-workspace) passed against a real production account: login,
token refresh, the family list with its Komp screens, and the feed. Those parts are
marked "confirmed" below; the rest, including every write call, is still derived from
the app. Update this file when behaviour is confirmed or changes.

## Environments

| Role | Production | Staging |
|---|---|---|
| API (auth, families) | `https://api.komp.family` | `https://staging-api.komp.family` |
| Stories (feed, media) | `https://api.komp.family/komp/features/stories` | `https://staging-api.komp.family/komp/features/stories` |
| Auth (FusionAuth/OIDC) | `https://auth.komp.family` | `https://staging-auth.komp.family` |
| EV gateway | `https://ev-gateway.komp.family` | `https://staging-ev-gateway.komp.family` |

`{api}` and `{stories}` below are the first two rows.

FusionAuth constants from the bundle:

| | Production | Staging |
|---|---|---|
| tenantId | `b0b8de3e-05a3-49dc-9f5d-d0fed9470b85` | `c51ca442-768f-497b-9861-3a10d657d120` |
| clientId (`application_id`) | `1809d42e-936c-4106-b36c-e668e227981a` | `37d7e8f9-d900-4383-ae17-5e2fc049ec99` |

Every API call sends `Authorization: Bearer <access token>`. No other headers are
needed (the `X-Platform`/`X-Version` headers in the bundle belong to RevenueCat).

## Login (e-mail and password)

The app's `loginWithEpw` (e-mail/password) is what the server uses:

```
POST {api}/auth/login
{"application_id": "<clientId>", "login_id": "<e-mail>", "password": "<password>"}
→ {"token": "<JWT access token>", "refresh_token": "<refresh token>", ...}
```

The JWT's `sub` is the user id and `exp` its expiry; the app renews when `exp` has passed.
Login with e-mail and password and the refresh call are **confirmed** (2026-12-29).

```
POST {api}/auth/refresh
{"refresh_token": "<refresh token>", "application_id": "<clientId>"}
→ {"token": "...", "refresh_token": "..."}

PUT {api}/auth/-/logout   {"refresh_token": "..."}
GET {api}/auth/-/profile
```

FusionAuth may answer 2xx without a token when the account needs an extra step
(verified e-mail, two-factor). The server reports that as an error.

The EV gateway config also declares two unauthenticated events,
`request_login_code` and `use_login_code`. Nothing else in the bundle names them, the
app's login hook (`useLoginWithEpw`) calls `auth/login` with a password, and their
purpose is unknown. The server does not use them.

## Families and Komp screens

```
GET {api}/komp/-/families          the user's families
GET {api}/komp/families/{familyId} one family, with "komps"
```

A family has `id`, `name` and `komps[]`; each Komp has `id`, `frame_id`, `name`,
`status`, `product_code`, `software_version`. Stories are posted to a `frame_id`.
**Confirmed** (2026-12-29): the server finds the families and their Komp screens.
The shape of the list answer is not confirmed: the server accepts a bare list or a
list under `families`, `items` or `data`, and reads each family in full when the
list leaves out `komps`.

Other family calls in the app: `PATCH komp/families/{id}` (`name`,
`disable_family_social_features`), `PUT …/restrictions`, `…/users/{userId}`
(`PATCH` role, `DELETE`), `…/invitations` (`POST {name, role}`, `DELETE /{id}`),
`POST komp/-/families`, `POST komp/-/invitations` (join with a keyword).

## Feed

```
GET {stories}/families/{familyId}?offset=0&limit=25&enable_social_features=false
→ {"offset": 0, "count": <total>, "stories": [...]}
```

A story has `id`, `frame_id`, `ttl`, `private`, `created_at`, `scheduled_at`,
`expire_at`, `author` (`first_name`, `username`, `profile_picture`, `is_admin`) and
`content` (`type`, `text`, `source`, …). Types: `image`, `image_with_text`,
`message`. Media must be fetched with the Bearer token. The response shape
(`offset`, `count`, `stories`) and the `image` type are **confirmed** (2026-12-29). The server shows only id,
frame, type, text, the author's first name and the times: no media URLs.

## Posting

App defaults: `ttl` `172800` (seconds, 48 hours), `display_duration` `20` (seconds).
Both are sent as strings. The app sends a `Client-Request-ID` header (a UUID) with new
stories.

| Action | Method | Path | Body |
|---|---|---|---|
| Photo | `POST` | `{stories}/media/frame/{frameId}/image` | multipart: `file`, `type` (`image` or `image_with_text`), `ttl`, `display_duration`, and with a caption `text`, `text_color`, `background_color`, `text_position` (`top`, `center`, `bottom`) |
| Message | `POST` | `{stories}/media/frame/{frameId}/message` | JSON: `type`, `text`, `ttl`, `private`, `display_duration`, `background_color`, `text_color` |
| Edit | `PATCH` | `{stories}/stories/{storyId}/media/frame/{frameId}` | `type`, `background_color`, `display_duration`, `private`, `scheduled_at`, `text`, `text_color`, `text_position`, `ttl` |
| Delete | `DELETE` | `{stories}/stories/{storyId}/media/frame/{frameId}` | – |
| Like / unlike | `POST` / `DELETE` | `{stories}/families/{familyId}/stories/{storyId}/likes` | – |
| Comments | `GET` | `{stories}/families/{familyId}/stories/{storyId}/comments` | – |

The app treats HTTP 200 and 409 on upload as done. The answer's shape is not
confirmed; the server looks for `id` or `story.id` and otherwise says to check the feed.
Whether `private` is accepted on photo uploads is not confirmed (the app sends it
only with messages and edits).

## Other services (context only)

- Sentry: `https://sentry.komp.family/7`.
- RevenueCat for subscriptions.
- Help and terms: `help.komp.family`, `komp.family/terms-and-conditions`.

## Reproducing

1. Download the XAPK for `com.noisolation.ev1.release` and extract `index.android.bundle`.
2. Decompile with `hermes-dec` (`hbc-decompiler`).
3. Search the output for `auth/login`, `komp/-/families`, `/media/frame/`,
   `enable_social_features` and `refreshPath`.
