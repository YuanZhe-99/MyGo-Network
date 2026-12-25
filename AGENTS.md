# Maintaining MyGo-Network

## Reading order

Read `doc/en-us/README.md`, `architecture.md`, `app-integration.md`, `functions/INDEX.md` and the relevant concept pages first. Then read declaration comments and verify behavior in source. Follow `.agents/skills/mygo-maintenance` for MyGo conventions.

## Workflow

Fetch all remotes and check for divergence before editing. Check the stable Go release and pinned upstream EasyTier and MyGo tags. Plan nontrivial work in `PLAN.md` and remove finished items. Preserve unrelated work. Add a failing regression test before a fix. Verify the narrow case, then the full gate. Report evidence, gaps, versions and masked remotes in English and Chinese. Never release, tag or push without explicit confirmation.

## Function Explanation Layer

Write a purpose sentence on every type, function and method. For nontrivial declarations add concise `Inputs:`, `Returns:`, `Side effects:` and `Notes:` lines where relevant. Keep comments current. Document changes in the same changeset, including the function index. Mirror `doc/en-us` in `doc/zh-cn` with matching files, heading levels, table rows and fenced code. Update the translation glossary for new terms.

## Behavior contract

Keep `MyGo-Network` headless and domain-focused: do not import `MyGo-UI`, a GUI or windowing library, or consuming application repositories. Keep filesystem, local credential and bundle-signature primitives in `MyGo-Helper`, and keep daemon lifecycle, VPN ownership and user interface views in consuming applications.

Separate deterministic `4x4` `NodeID` addressing from cryptographic authentication: applications keep their own CSPRNG private keys (`Ed25519`, `ML-DSA-65`, ECDSA, TLS certificates) and never derive secret keys from OS fingerprints. Never expose `network_secret`, raw TOML documents, `tailscaled.state`, private keys or `NetKey` HMAC material over `mygo-netbridge/v1`; publish only non-reversible `netkey.NetKey.PublicID()` values for duplicate-network arbitration. Exclude proxy TUNs, `198.18.0.0/15` Fake-IPs (`dialer.ErrFakeIPBlocked`) and Fusion or DNS sentinel addresses (`100.100.100.2`, `100.100.100.53`, `100.100.100.100`, `100.100.100.101`, `fd4d:7947:6f00::1`, `169.254.53.53`, `127.0.0.153`) from advertised endpoints, and never treat a `127.0.0.1` remote socket address alone as proof of same-host origin. Download official EasyTier cores (`etcores`) only on explicit caller request and verify SHA-256 digests before atomic installation. Use only public import paths for consumers. Obtain confirmation before changing a behavior contract. License is MIT. Record upstream notices and preserve license boundaries.

## Verification

```sh
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go test ./...
go run ./tools/checkdocs
go list -deps ./...
```

Use a supported CGO target for race checks, and verify `GOOS=android GOARCH=arm64` compilation where supported. State what was actually run.

## Remotes and privacy

`origin` is `<local_gitea_address>` and `github` is `git@github.com:YuanZhe-99/MyGo-Network.git`. Only use that placeholder for private addresses. Never write private hosts, ports, credentials, keys, user data, machine paths or fetched binaries into tracked files or commit messages.
