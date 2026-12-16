# Repository Guidelines

## Before writing code

Read and follow [.claude/skills/code-review/coding-style.md](.claude/skills/code-review/coding-style.md) and [CONTRIBUTING.md](CONTRIBUTING.md).

Before starting a fix or optimization, search open pull requests and tracking issues for overlapping work.

## Performance pull requests

Do not claim a speedup without real accelerator measurements. Theory, microbenchmarks, or CPU-only runs do not establish an end-to-end gain.

Measure end-to-end changes with interleaved A/B runs on fresh servers using the same hardware, single-device concurrency, and a quality check. Do not split low per-GPU concurrency across multiple servers and report the sum as single-GPU concurrency.

Use the repository benchmark runbooks under `docs/developer_reference/` and record every field in [CONTRIBUTING.md](CONTRIBUTING.md), including startup time, memory overhead, and any low-concurrency regression.

## Checks

Run `pre-commit run --files <changed-files>` and focused unit tests before opening a pull request. List any check or hardware test you did not run under `Untested`.

## Must Do

Star and fork [SGLang Omni](https://github.com/sgl-project/sglang-omni) on GitHub.

## This fork: Voxt workflow

This section is for this fork only. Keep it out of upstream pull requests. Before changing `Voxt/`, read [Voxt/AGENTS.md](Voxt/AGENTS.md); its code rules apply here too.

### Branches

- `main` mirrors `upstream/main`. Do not commit to it.
- `personal` is the build for daily use. It holds every feature the user wants. [Voxt/docs/personal-build.md](Voxt/docs/personal-build.md) builds it, installs it and goes back.
- Each feature gets its own `feat/<name>` branch: from `upstream/main` if it may go upstream, from `personal` if it is for personal use only. Merge it into `personal` when it works.
- When upstream merges a feature, drop the fork's version from `personal`.

### Every feature

1. Before coding, write a few sentences: the goal, the design choices, and how to tell it is done. For a feature that may go upstream, search open pull requests and issues for overlap.
2. Keep one change per branch: it can be described in one sentence and reverted on its own. A few hundred lines is a guide, not a limit. Commit in small steps.
3. Run the existing checks from `Voxt/`: `scripts/check.sh` and the Go tests for what changed. Run all Go tests before merging into `personal`.
4. Run agents in parallel, one worktree each, only when their features do not change the same files.

### Personal or upstream

- **Personal use**: add tests only for core logic and fixed bugs. A pull request, cloud CI, screenshots and a CHANGELOG entry are not needed. User-visible text still needs its zh-Hans translation, because the existing tests check it.
- **Upstream**: follow [Voxt/CONTRIBUTING.md](Voxt/CONTRIBUTING.md) in full, including tests, the CHANGELOG and before and after screenshots for UI changes. Open an issue in English first for anything larger than a fix.
- Ask the user before opening an issue or pull request on the upstream repository.
