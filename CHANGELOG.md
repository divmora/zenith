# Changelog

## [0.5.0](https://github.com/divmora/zenith/compare/v0.4.2...v0.5.0) (2026-12-27)


### Features

* add zenith revise, which continues an existing branch ([#72](https://github.com/divmora/zenith/issues/72)) ([03c7099](https://github.com/divmora/zenith/commit/03c7099a00a6db3add782b268e2c211aa23c36bd))
* add zenith scan, which reports problems as findings ([#66](https://github.com/divmora/zenith/issues/66)) ([a4be31a](https://github.com/divmora/zenith/commit/a4be31aac8b2beb52c42fd041e1866659048ff47)), refs [#63](https://github.com/divmora/zenith/issues/63)
* review the change in a separate pass before finishing ([#71](https://github.com/divmora/zenith/issues/71)) ([8b1b180](https://github.com/divmora/zenith/commit/8b1b180c2a4d193706cdbeec6f54d6f58b191dc0))


### Bug Fixes

* **harness:** keep the prompt cache when a plan is approved ([#73](https://github.com/divmora/zenith/issues/73)) ([accde26](https://github.com/divmora/zenith/commit/accde2645300dd554fc197fbc0a011dee160a55e)), refs [#69](https://github.com/divmora/zenith/issues/69)
* **review:** handle admitted gaps, hidden costs and debatable readings ([#75](https://github.com/divmora/zenith/issues/75)) ([851a239](https://github.com/divmora/zenith/commit/851a23992c5b93ea79ddad1a774af558c592fc84)), refs [#74](https://github.com/divmora/zenith/issues/74)

## [0.4.2](https://github.com/divmora/zenith/compare/v0.4.1...v0.4.2) (2026-12-25)


### Bug Fixes

* **publish:** push through the configured proxy ([#61](https://github.com/divmora/zenith/issues/61)) ([36f11ab](https://github.com/divmora/zenith/commit/36f11ab9b5b163b67d3b3edc87c5bb4f9029d9cb))

## [0.4.1](https://github.com/divmora/zenith/compare/v0.4.0...v0.4.1) (2026-12-25)


### Bug Fixes

* **harness:** drop outdated signed reasoning on resume and compaction ([#58](https://github.com/divmora/zenith/issues/58)) ([52f1c09](https://github.com/divmora/zenith/commit/52f1c0976084fe42cd3474691b0766285fb2c121)), refs [#56](https://github.com/divmora/zenith/issues/56)
* **harness:** keep the first changed file's path whole in the stopped summary ([#60](https://github.com/divmora/zenith/issues/60)) ([9fd4d14](https://github.com/divmora/zenith/commit/9fd4d14977a0721054e13ad66caa4a886a9b82c2)), refs [#57](https://github.com/divmora/zenith/issues/57)

## [0.4.0](https://github.com/divmora/zenith/compare/v0.3.1...v0.4.0) (2026-12-24)


### Features

* default the context window to the model's own ([#55](https://github.com/divmora/zenith/issues/55)) ([8cb2f7a](https://github.com/divmora/zenith/commit/8cb2f7aaf6429a70131f59868aca33c5e78ecd77)), refs [#43](https://github.com/divmora/zenith/issues/43)
* **harness:** name branches after the change, not the task ([#52](https://github.com/divmora/zenith/issues/52)) ([864015d](https://github.com/divmora/zenith/commit/864015d46098f6dd2a296e49f905bc19098529f0))


### Bug Fixes

* **harness:** don't flag files zenith was given in the summary ([#54](https://github.com/divmora/zenith/issues/54)) ([bf1c3ff](https://github.com/divmora/zenith/commit/bf1c3ffdac2e89453f73268138f18b53f1e6661e)), refs [#42](https://github.com/divmora/zenith/issues/42)

## [0.3.1](https://github.com/divmora/zenith/compare/v0.3.0...v0.3.1) (2026-12-22)


### Bug Fixes

* **docker:** install Debian security fixes in the image ([#49](https://github.com/divmora/zenith/issues/49)) ([a87d102](https://github.com/divmora/zenith/commit/a87d102c4b7838a0da7c285644d4bdfea564dd19))

## [0.3.0](https://github.com/divmora/zenith/compare/v0.2.0...v0.3.0) (2026-12-13)


### Features

* add --branch-prefix for branch-name push rules ([#35](https://github.com/divmora/zenith/issues/35)) ([71691ca](https://github.com/divmora/zenith/commit/71691ca3ab0416036ab81799ffdf5b7916207af4)), closes [#34](https://github.com/divmora/zenith/issues/34)
* let the agent write the commit subject and make its prefix configurable ([#38](https://github.com/divmora/zenith/issues/38)) ([4ef0156](https://github.com/divmora/zenith/commit/4ef01569965b2c8d8e2d1e6bc11dcadbc420d81c)), closes [#31](https://github.com/divmora/zenith/issues/31)
* report cost per run and add --max-cost ([#39](https://github.com/divmora/zenith/issues/39)) ([a0905e9](https://github.com/divmora/zenith/commit/a0905e9bf7f88b27820b212ec4982f5a52341527)), closes [#33](https://github.com/divmora/zenith/issues/33)


### Bug Fixes

* keep spaces between streamed reasoning chunks in progress output ([#37](https://github.com/divmora/zenith/issues/37)) ([360a28c](https://github.com/divmora/zenith/commit/360a28c68c5061a17841248e4e0156d6a563ed04)), closes [#32](https://github.com/divmora/zenith/issues/32)

## [0.2.0](https://github.com/divmora/zenith/compare/v0.1.1...v0.2.0) (2026-12-13)


### Features

* make the commit author and committer configurable ([#29](https://github.com/divmora/zenith/issues/29)) ([a073691](https://github.com/divmora/zenith/commit/a073691b6afb1fd15f591e1dcf6b472bab2622ce)), closes [#28](https://github.com/divmora/zenith/issues/28)

## [0.1.1](https://github.com/divmora/zenith/compare/v0.1.0...v0.1.1) (2026-12-13)


### Bug Fixes

* address the issues from the 0.1.0 end-to-end test ([#20](https://github.com/divmora/zenith/issues/20)) ([35d08ed](https://github.com/divmora/zenith/commit/35d08edb58fff3a0f36ef7b8bd66d027548616d5))

## 0.1.0 (2026-11-26)


### Features

* initial release ([8d8f48b](https://github.com/divmora/zenith/commit/8d8f48bf1d24a9ac1351aaefd8190b1f69f42b08))
* initial release ([8d8f48b](https://github.com/divmora/zenith/commit/8d8f48bf1d24a9ac1351aaefd8190b1f69f42b08))
