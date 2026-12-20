# Changelog

## [0.3.1](https://github.com/tx0tx/slacker/compare/v0.3.0...v0.3.1) (2026-12-20)


### Features

* **socketmode:** log connected, with Slack's connection count, on hello ([#28](https://github.com/tx0tx/slacker/issues/28)) ([0d884b9](https://github.com/tx0tx/slacker/commit/0d884b94afbda1ca704caa2239aeb0237a57ca1f))


### Bug Fixes

* **deps:** build with go1.27.5 for the net/http and encoding/json fixes ([#29](https://github.com/tx0tx/slacker/issues/29)) ([2d317fa](https://github.com/tx0tx/slacker/commit/2d317fafa99eed233f10d0b2d90cc72ceb13ae08))

## [0.3.0](https://github.com/tx0tx/slacker/compare/v0.2.0...v0.3.0) (2026-12-06)


### ⚠ BREAKING CHANGES

* **slack:** after retries, the error is a *retry.Exhausted that unwraps to *RateLimitedError; errors.Is(err, ErrRateLimited) and errors.As still match. A Retry-After over 30 seconds ends the retry.
* **events:** event, block action, shortcut and view_closed handler errors no longer reach the transport (HTTP 500 / Socket Mode log); they go to the logger and events.WithOnError.

### refactor

* **slack:** retry rate-limited calls with tx0tx/retry ([d7f7810](https://github.com/tx0tx/slacker/commit/d7f781075863c84f66212976e28ed80d8f7b6af2))


### Features

* **app:** declare custom workflow steps in the manifest ([89f0fa5](https://github.com/tx0tx/slacker/commit/89f0fa58a90d9c331ba3cfaf4a37ba4f8d2012b4))
* **events:** acknowledge first and run handlers in the background ([f7ab99a](https://github.com/tx0tx/slacker/commit/f7ab99aa941895690b2e47a407f2ffadbb72427d))
* **oauth:** add the OAuth v2 install flow and rotating tokens ([13a0620](https://github.com/tx0tx/slacker/commit/13a0620cef4d7f2e5bc20e17ce18fb46768e5fdb))
* **slack:** add typed message, view and reaction methods, file upload and pagination ([4c3242f](https://github.com/tx0tx/slacker/commit/4c3242fdcd7c603bc99a86018d3e4f9cfc164e2d))
* **slack:** pace calls by documented rate-limit tier ([2688fa8](https://github.com/tx0tx/slacker/commit/2688fa87951b04efe9fe80dd0afb9f7de2db74f3))
* **slacktest:** add a fake Web API server and signed request helpers ([1d06115](https://github.com/tx0tx/slacker/commit/1d06115100dcf1485886d40bf1445495575e43c8))
* support AI assistant threads and custom workflow steps ([57429d6](https://github.com/tx0tx/slacker/commit/57429d6763c25b5826cefe37b741fd477130fd25))

## [0.2.0](https://github.com/tx0tx/slacker/compare/v0.1.0...v0.2.0) (2026-12-04)


### ⚠ BREAKING CHANGES

* import paths are now github.com/tx0tx/slacker/pkg/<name>, and slackgen no longer has a generate subcommand (use make generate).

### refactor

* adopt golang-standards project layout ([90220c3](https://github.com/tx0tx/slacker/commit/90220c3eeabd74dbbf0ec5f02e25eecefb2b30fd))


### Documentation

* add badges and OpenSSF Scorecard ([fd739dc](https://github.com/tx0tx/slacker/commit/fd739dc4909eeb4e057c8e1acb5702c2f9fc032b))

## 0.1.0 (2026-11-30)


### ⚠ BREAKING CHANGES

* the module is now github.com/tx0tx/slacker; update imports.

### refactor

* move the module path to github.com/tx0tx/slacker ([477c96c](https://github.com/tx0tx/slacker/commit/477c96c19daa5e2708a9ba48edb8d4a19be853bc))


### Features

* add block kit builders with documented-limit validation ([4c118ef](https://github.com/tx0tx/slacker/commit/4c118ef7ff27731caf0fcdc406d78e4d62e317ca))
* add events router with request signing and a socket mode client ([162851b](https://github.com/tx0tx/slacker/commit/162851b0c08b15cdbd1832f2e96be152f2b8fc97))
* add web api client with 429 retries and an incoming webhook sender ([f3ac7c1](https://github.com/tx0tx/slacker/commit/f3ac7c1ab166241a069f0edc6269a50fbd0cd560))
* derive app manifests and scopes from app options ([0ad70ee](https://github.com/tx0tx/slacker/commit/0ad70eef21f26c1d0b18b596610e91cee561ed97))
* generate manifest types and method, event and scope tables from the pinned specs ([3e565af](https://github.com/tx0tx/slacker/commit/3e565af44c695db3f6a43aa1820e35f30e970627))
* pin slack specs and add the docs.slack.dev reference extractor ([feeb1a6](https://github.com/tx0tx/slacker/commit/feeb1a668f1bb89a433d534cee5484e472fa7d4e))


### Documentation

* add readme ([dfc684b](https://github.com/tx0tx/slacker/commit/dfc684b343b9ca30e98c83fba3d234b2be9660de))
