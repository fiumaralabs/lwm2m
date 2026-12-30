# Prepared pion/dtls patch

This patch adds `TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256` (0xC023) using pion's existing DTLS 1.2 CBC protection. It is prepared for owner review and has not been submitted upstream. It does not change the LwM2M runtime.

Base: pion/dtls `v4.0.0-rc.3`, commit `141c5f334f3120fdf6e57ef60f33da0f08b25660`. `go.mod` has since moved to v4.0.4, where neither patch in this directory applies as is: rebase before submitting. Pion's code and this patch are MIT licensed; see pion/dtls `LICENSE`.

## Check and apply

From the root of this repository, with Git configured with a committer name and email:

```sh
patch="$(pwd)/upstream/pion-dtls/0001-Add-ECDHE-ECDSA-AES-128-CBC-SHA-256-cipher-suite.patch"
scratch="$(mktemp -d)"
git clone https://github.com/pion/dtls.git "$scratch/dtls"
git -C "$scratch/dtls" checkout --detach 141c5f334f3120fdf6e57ef60f33da0f08b25660
git -C "$scratch/dtls" apply --check "$patch"
git -C "$scratch/dtls" am "$patch"
(cd "$scratch/dtls" && go test ./... > "$scratch/pion-test.log" 2>&1)
tail -20 "$scratch/pion-test.log"
```

Git has no `git am --check` option. The script uses `git apply --check` followed by a real `git am` in a disposable clone instead. The applied tree was checked against the prepared commit.

The command above passed in the applied clone: **30 packages passed**, with other packages reporting no test files. The added registry test fails on the base and passes with the patch. An extra OpenSSL 3.6.4 interoperability check passed in both client and server directions:

```sh
go test -tags openssl ./e2e -run '^TestPionOpenSSLE2E$/^Simple$/.*/TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256$' -v -count=1
```

This is software interoperability evidence, not a claim about hardware.

## Unknown PSK identity alert

`0002-Send-unknown-PSK-identity-alert.patch` lets a server PSK callback return `dtls.ErrUnknownPSKIdentity`, including wrapped errors, to send the fatal `unknown_psk_identity` alert (115). Other callback errors still send `internal_error` (80). The client callback receives a server identity *hint*, not a client identity, and is unchanged. This patch is optional (RFC 4279 makes sending alert 115 a MAY) and is not being submitted upstream ([#953](https://github.com/fiumaralabs/lwm2m/issues/953) is closed). It is kept here for reference.

The base is pion/dtls `v4.0.0-rc.3`, commit `141c5f334f3120fdf6e57ef60f33da0f08b25660`. The patch applies independently on that base and also after 0001, although the patches modify different files. From this repository's root:

```sh
patch="$(pwd)/upstream/pion-dtls/0002-Send-unknown-PSK-identity-alert.patch"
scratch="$(mktemp -d)"
git clone https://github.com/pion/dtls.git "$scratch/dtls"
git -C "$scratch/dtls" checkout --detach 141c5f334f3120fdf6e57ef60f33da0f08b25660
git -C "$scratch/dtls" apply --check "$patch"
git -C "$scratch/dtls" am "$patch"
(cd "$scratch/dtls" && go test ./... > "$scratch/pion-test.log" 2>&1)
tail -20 "$scratch/pion-test.log"
```

For the stacked check, apply 0001 with `git am` after checkout, then run the `git apply --check` and `git am` commands above for 0002. Both sequences passed. Git does not provide `git am --check`; `git apply --check` plus an actual `git am` in a disposable clone checks and applies the mail patch instead. The applied 0002 clone passed `go test ./...`: **30 packages passed**, with other packages reporting no test files. The new handshake test observed alert 80 on the unpatched base and alert 115 after the change; it also checks that unrelated errors remain alert 80.
