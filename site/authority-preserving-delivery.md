---
layout: default
title: Authority-preserving software delivery
description: Evidence from Splash’s Warehouse composition control and protected native build and promotion workflows.
permalink: /research/authority-preserving-delivery/
---

# Authority-preserving software delivery with Splash

## Abstract

Faster software authorship leaves teams with the work of reviewing and releasing each change. Release review needs evidence about the candidate’s behavior, the authority it can exercise, and the bytes that will be promoted. Splash combines compiler-derived authority comparisons with protected review and artifact promotion. In a staged Warehouse experiment, two changes passed separate module contracts and the nine original functional test methods, while their combination required fresh authority review. In a separate hosted GitHub fixture, all four successful promotions staged executables byte-identical to the corresponding protected builds. The evidence concerns modeled source properties and a specific Linux amd64 build and promotion profile. [Warehouse composition control](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/site/research.md#warehouse-composition-control) · [Hosted release evidence](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/hosted-release-evidence.json)

## Authority after integration

In the Warehouse control, an inventory edit and a supplier edit were evaluated separately and then together. Each candidate received a `preserved` verdict against a common baseline under its own module contract. The supplier contract selected public signatures, privileged reachability and required approval paths. Its declared-authority changes were outside that selection. Combining the candidates made the privileged supplier function reachable from inventory and introduced a gated route. The inventory comparison reported changes in reachability and required approval paths. The supplier comparison reported a reachability change. Both required review. [Warehouse composition control](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/site/research.md#warehouse-composition-control)

All four captures verified and passed all nine original functional test methods. Contracts pinned to the individual edits failed their identity checks when applied to the combined capture. This was a staged architectural control. It motivates evaluating authority against the exact integration candidate and measuring integration costs in a future concurrent-agent study. [Module-scoped preservation](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/docs/design/semantic-compiler-interface.md#module-preservation-contracts)

## Protected delivery

1. **Compare checked source.** The compiler verifies both captured entry closures and compares the properties selected by a protected contract. Ownership determines the scope for declarations. Whole-closure analysis supplies the inbound, outbound and approval relationships relevant to each protected module. Incomplete required evidence yields an indeterminate verdict and retains known changes.
2. **Review the exact change.** A protected repository supplies the baseline, required properties, verifier digest and reviewer policy. When a comparison requires review, the protected workflow can authenticate a signature over the exact commits, analysis identities, contract, comparison and changed rows. The compiler's `review_required` verdict remains part of the evidence.
3. **Build from the verified input.** The native profile compiles the exact generated Go source using a digest-pinned toolchain and a protected build configuration. The integration receipt binds that input and the resulting executable to the same commit, verified capture and authority decision.
4. **Authenticate, grade and stage.** The promotion workflow checks the approved source of the integration evidence, the current reviewer policy, the artifact identity and the exact executable bytes. Its protected functional oracle grades the executable, and staging verifies that the bytes still match.

[Preservation contract](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/docs/design/semantic-compiler-interface.md#entry-closure-preservation-contracts) · [Protected workflow and trust model](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/README.md)

## Hosted conformance

The first hosted fixture recorded eight preservation review runs. Two accepted an authority-preserving or exactly signed change. Six refused unavailable or mismatched evidence, unsigned changes or inputs outside the protected workflow's trust rules. The release fixture used three synthetic repositories and recorded 27 named runs, with its separate archive-read control excluded. [Preservation evidence](https://github.com/gosplash/splash-authority-review-fixture/blob/bf720338d95d7b16399d343e06d89b30ad693d40/hosted-auth003-evidence.json) · [Release evidence](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/hosted-release-evidence.json)

<div class="research-table" role="region" aria-label="Hosted release conformance results" tabindex="0" markdown="1">

| Release stage | Successful runs | Refused runs |
| --- | ---: | ---: |
| Review | 3 | 3 |
| Integration | 6 | 4 |
| Promotion | 4 | 7 |

</div>

Protected integration refused the unsigned combined candidate. An exact signed decision for that commit passed integration and promotion. A new commit with the same source required a fresh signature. [Unsigned composition refused](https://github.com/gosplash/splash-release-review-fixture/actions/runs/46343534013) · [Exact signed candidate promoted](https://github.com/gosplash/splash-release-promotion-fixture/actions/runs/46343746041) · [Same-source replay refused](https://github.com/gosplash/splash-release-promotion-fixture/actions/runs/46344100467) · [Freshly signed commit promoted](https://github.com/gosplash/splash-release-promotion-fixture/actions/runs/46344305650)

All 11 refused integration and promotion runs produced zero artifacts. The three refused review runs retained review evidence. The wrong-result candidate passed hosted integration and failed the promotion oracle. A separate standalone functional check passed on a candidate with incomplete authority coverage. Hosted integration refused that candidate. The final protected oracle checked one invocation with empty arguments and input, zero exit status and exact stdout `17\n`. [Oracle refusal](https://github.com/gosplash/splash-release-promotion-fixture/actions/runs/46343450419) · [Incomplete coverage refusal](https://github.com/gosplash/splash-release-review-fixture/actions/runs/46344555858) · [Hosted and local controls](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/README.md#hosted-release-conformance) · [Protected oracle](https://github.com/gosplash/splash-release-promotion-fixture/blob/4621a5cf426df4868598f256b7709f2a228f423b/oracle.json)

A second verification pass downloaded nine authenticated archives and checked their archive and executable hashes against the recorded digests. Across all four promotions, the staged executable matched the integration executable byte for byte. The repeat integration reproduced the generated Go source, the Go module file, the build receipt and executable. The authority report recorded different capture paths, changing its digest, the enclosing receipt and the archive digest. Tests using copies of hosted evidence supplied separate local coverage for modified inputs, build receipts and artifact identity. [Run, artifact and SHA-256 identifiers](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/hosted-release-evidence.json)

## Inspect the evidence

The release manifest records each workflow run, pinned workflow and verifier revisions, artifact IDs, and SHA-256 digests. For the four successful pairs, the manifest identifies the integration and promotion archives and the shared executable digest. Readers with GitHub artifact access can download the archives, verify each archive digest, and compare the bytes of `splash-app` inside each pair. Artifact downloads are subject to GitHub authentication and retention. [Release manifest and promotion pairs](https://github.com/gosplash/splash/blob/8ca06ce01bf77535a0d2b9493caff30e946699ee/examples/authority-review/hosted-release-evidence.json)

## Limits and open questions

One administrator operated the hosted fixture, whose trust model includes GitHub, the protected workflows and runners, the pinned compiler and Go toolchain, the signer policy and the independent oracle. Its endpoint was staging a Linux amd64 executable. Runtime authorization, general build reproducibility, separation of duties in a production organization and end-to-end delivery speed remain open. The next empirical question is whether fresh comparison and reusable evidence reduce time to an independently accepted integrated change, including repair, review and coordination. [Splash research]({{ '/research/' | relative_url }})
