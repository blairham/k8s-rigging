# Changelog

## [0.7.1](https://github.com/blairham/k8s-rigging/compare/v0.7.0...v0.7.1) (2026-12-29)


### Fixed

* **apply:** wait for readiness by watching from the applied resourceVersion ([#77](https://github.com/blairham/k8s-rigging/issues/77)) ([18dfd4a](https://github.com/blairham/k8s-rigging/commit/18dfd4a983ea1ce375d8eaa6d4ed00a16d241a19)), closes [#76](https://github.com/blairham/k8s-rigging/issues/76)

## [0.7.0](https://github.com/blairham/k8s-rigging/compare/v0.6.0...v0.7.0) (2026-12-28)


### ⚠ BREAKING CHANGES

* the k8s-rigging command and its release archives are retired. Run stacks through a host that launches the engine plugin (kind-compose with engine: k8s-rigging), or embed the library as examples/lifecycle does. Library packages are unchanged.

### Added

* honor the model's files, init, sidecars, fsGroup and shell commands; deprecate the kubernetes block forms ([#71](https://github.com/blairham/k8s-rigging/issues/71)) ([d3f4fd9](https://github.com/blairham/k8s-rigging/commit/d3f4fd91ee662e08777ba20fce3d52aeccebfae4)), closes [#68](https://github.com/blairham/k8s-rigging/issues/68)
* **image:** build stack images and push them to the cluster's registry ([#73](https://github.com/blairham/k8s-rigging/issues/73)) ([430f7d9](https://github.com/blairham/k8s-rigging/commit/430f7d9fa5898f42a1aae06362d9735377ec927c)), closes [#69](https://github.com/blairham/k8s-rigging/issues/69)
* retire the k8s-rigging CLI; the library and engine plugin remain ([#74](https://github.com/blairham/k8s-rigging/issues/74)) ([deb3151](https://github.com/blairham/k8s-rigging/commit/deb3151f4556b62ec4298acecb909047bab445c7)), closes [#70](https://github.com/blairham/k8s-rigging/issues/70) [#13](https://github.com/blairham/k8s-rigging/issues/13) [#10](https://github.com/blairham/k8s-rigging/issues/10)

## [0.6.0](https://github.com/blairham/k8s-rigging/compare/v0.5.0...v0.6.0) (2026-12-28)


### Added

* k8s-rigging engine plugin (stack/engine/k8s-rigging) ([#67](https://github.com/blairham/k8s-rigging/issues/67)) ([32876a1](https://github.com/blairham/k8s-rigging/commit/32876a1564942dfbeeede271fa35de55d4429284))


### Fixed

* **readme:** put the stack example back first in the quick start ([#64](https://github.com/blairham/k8s-rigging/issues/64)) ([684038b](https://github.com/blairham/k8s-rigging/commit/684038b49d417b9d3d1fd96704525cf8b3ea034c)), closes [#63](https://github.com/blairham/k8s-rigging/issues/63)

## [0.5.0](https://github.com/blairham/k8s-rigging/compare/v0.4.0...v0.5.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **cluster:** package cluster/existing is removed. Open a session with cluster-providers' existing provider and wrap it with cluster.FromProvider. A missing context is now that module's cluster.NotFoundError rather than existing.ContextError.

### Added

* **cluster:** reach clusters through cluster-providers ([#51](https://github.com/blairham/k8s-rigging/issues/51)) ([7ecfcd8](https://github.com/blairham/k8s-rigging/commit/7ecfcd87af1fd992287e70a7b7beca6a91c19a30))

## [0.4.0](https://github.com/blairham/k8s-rigging/compare/v0.3.0...v0.4.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **render:** rendered pods change, so every workload rolls once on the next apply, and a pod that relied on its API token without holding Leases, on escalating privileges, or a sidecar that read the service's claims needs the matching opt-out.

### Added

* **capability:** serve Ingress through the cluster's default class ([#41](https://github.com/blairham/k8s-rigging/issues/41)) ([d78fb8b](https://github.com/blairham/k8s-rigging/commit/d78fb8bad5cddc41cd9100f5d797a95461baf301))
* **render:** grant a service the Leases it holds or reads ([#40](https://github.com/blairham/k8s-rigging/issues/40)) ([79890a3](https://github.com/blairham/k8s-rigging/commit/79890a376ca3fc6ef7147c4834c54b83b5276e90))
* **render:** harden every pod by default ([#49](https://github.com/blairham/k8s-rigging/issues/49)) ([e626f31](https://github.com/blairham/k8s-rigging/commit/e626f31520e4262bc0e25eebf68e94609267bfc6))
* **render:** label a service's objects with app.kubernetes.io/name ([#42](https://github.com/blairham/k8s-rigging/issues/42)) ([c080d12](https://github.com/blairham/k8s-rigging/commit/c080d1289ece2ab479e1513fd797a9c47058518a))
* **render:** let a service live in a namespace of its own ([#39](https://github.com/blairham/k8s-rigging/issues/39)) ([0bdcaf6](https://github.com/blairham/k8s-rigging/commit/0bdcaf6c5fb79ad07414f69adc1ac2f04209906b))
* **render:** let the caller annotate a service's pod template ([#46](https://github.com/blairham/k8s-rigging/issues/46)) ([c679e82](https://github.com/blairham/k8s-rigging/commit/c679e82887bcef36f2c9db7ab499e41c9b79b212))
* **render:** pull an image again when its tag is re-pushed ([#44](https://github.com/blairham/k8s-rigging/issues/44)) ([fb4eb11](https://github.com/blairham/k8s-rigging/commit/fb4eb11c486d3c719c35b00f5edfc6f10a0217cf))
* **stack:** bound a service's ephemeral storage ([#45](https://github.com/blairham/k8s-rigging/issues/45)) ([2242442](https://github.com/blairham/k8s-rigging/commit/2242442ef1b8bd42e90e3d197bd7620d24a5b518))
* **stack:** let the caller name the environment's namespace ([#43](https://github.com/blairham/k8s-rigging/issues/43)) ([3cbd8b5](https://github.com/blairham/k8s-rigging/commit/3cbd8b5bd3a5038685fffd90ada08e69f40752d3))


### Fixed

* **render:** declare a sidecar's port on the sidecar alone ([#48](https://github.com/blairham/k8s-rigging/issues/48)) ([79d8d9f](https://github.com/blairham/k8s-rigging/commit/79d8d9f840bc798452f93a3fa8bcbb0e84e15123))
* **stack:** refuse Deployment replicas that would share a claim ([#47](https://github.com/blairham/k8s-rigging/issues/47)) ([340984b](https://github.com/blairham/k8s-rigging/commit/340984b8c9993b7014f07bdc72f22548e3088eb9))

## [0.3.0](https://github.com/blairham/k8s-rigging/compare/v0.2.0...v0.3.0) (2026-12-24)


### Added

* **render:** mount a secret file with its declared mode ([#36](https://github.com/blairham/k8s-rigging/issues/36)) ([c61f3b9](https://github.com/blairham/k8s-rigging/commit/c61f3b90e18d9b464a7ca2ae5790bfbd547b991c))
* **render:** render anonymous volumes and sized tmpfs volumes ([#35](https://github.com/blairham/k8s-rigging/issues/35)) ([f0576a2](https://github.com/blairham/k8s-rigging/commit/f0576a2ab9eb72a43b6a3844697e0d2c5751c4b3))

## [0.2.0](https://github.com/blairham/k8s-rigging/compare/v0.1.0...v0.2.0) (2026-12-24)


### Added

* **render:** environment variables from the pod's own fields ([#30](https://github.com/blairham/k8s-rigging/issues/30)) ([96b5c9b](https://github.com/blairham/k8s-rigging/commit/96b5c9b6dafb6d1c62fefe87aa10595dd38d1b7f))
* **render:** give sidecars their own ports, readiness and resources ([#27](https://github.com/blairham/k8s-rigging/issues/27)) ([1588b50](https://github.com/blairham/k8s-rigging/commit/1588b50da598c01e0e42cabf2894b332ec873ee6))
* **render:** let a container opt out of the service's environment ([#32](https://github.com/blairham/k8s-rigging/issues/32)) ([b7ba7d4](https://github.com/blairham/k8s-rigging/commit/b7ba7d45af6b22effce9ed39a49703f8dd2d0cdb))
* **render:** let an init or sidecar container own its files ([#29](https://github.com/blairham/k8s-rigging/issues/29)) ([29ea0aa](https://github.com/blairham/k8s-rigging/commit/29ea0aa3e73de74dfdec5e050b48d1b8812d4765))
* **render:** name the container, annotate the workload, tune the Service ([#31](https://github.com/blairham/k8s-rigging/issues/31)) ([4c9c838](https://github.com/blairham/k8s-rigging/commit/4c9c83852bab256b2a493b3e0fb07f81c8c2ffd8))
* **render:** never pull images the caller loaded onto the nodes ([#28](https://github.com/blairham/k8s-rigging/issues/28)) ([8e6272c](https://github.com/blairham/k8s-rigging/commit/8e6272c88f7530cdf087b686e1e6451f88609462))


### Fixed

* **apply:** keep a wait's pod state when the pods cannot be read ([#34](https://github.com/blairham/k8s-rigging/issues/34)) ([30cbb8f](https://github.com/blairham/k8s-rigging/commit/30cbb8f8cff80b20c17abd9cdad1bc3609fb324f))

## [0.1.0](https://github.com/blairham/k8s-rigging/compare/v0.0.1...v0.1.0) (2026-12-24)


### Added

* **render:** let a Deployment service choose its rollout strategy ([#21](https://github.com/blairham/k8s-rigging/issues/21)) ([56ae700](https://github.com/blairham/k8s-rigging/commit/56ae700c621c9504605ff3ddb3804e8b5bdc8030))
* **render:** let a Job be cleaned up after it finishes ([#22](https://github.com/blairham/k8s-rigging/issues/22)) ([65c6dfd](https://github.com/blairham/k8s-rigging/commit/65c6dfd8c27e35d6664831c50a3dbffc1c013b98))
* **render:** let a service's pod own its volumes through a group ([#23](https://github.com/blairham/k8s-rigging/issues/23)) ([94f5807](https://github.com/blairham/k8s-rigging/commit/94f580714cfa14a31534c11ea6f9ba2e2daefd0a))
* **render:** run init and sidecar containers in a service's pod ([#25](https://github.com/blairham/k8s-rigging/issues/25)) ([6baa48a](https://github.com/blairham/k8s-rigging/commit/6baa48abdecf232ebd0e01e983ccb60cf781665b))
* **render:** write files into a service's containers from the stack ([#24](https://github.com/blairham/k8s-rigging/issues/24)) ([1496010](https://github.com/blairham/k8s-rigging/commit/1496010b69183d286b44ac3b3ea5320306a24610))

## [0.0.1](https://github.com/blairham/k8s-rigging/compare/v0.0.0...v0.0.1) (2026-12-23)


### Fixed

* **apply:** report a wait when it changes, with what the pods are doing ([#19](https://github.com/blairham/k8s-rigging/issues/19)) ([60d250e](https://github.com/blairham/k8s-rigging/commit/60d250e6788039d3607b8b56a0f3aa42ce0ff8f6)), closes [#11](https://github.com/blairham/k8s-rigging/issues/11)
* **cli:** report the model's problems and the kubernetes blocks' together ([#18](https://github.com/blairham/k8s-rigging/issues/18)) ([ac8111b](https://github.com/blairham/k8s-rigging/commit/ac8111b3b35bcaf1fabef1a437281655dd724dd0)), closes [#12](https://github.com/blairham/k8s-rigging/issues/12)
* **engine:** indent every problem in a check error ([#16](https://github.com/blairham/k8s-rigging/issues/16)) ([1894f63](https://github.com/blairham/k8s-rigging/commit/1894f63fd25c48613b60753d2c8a5f08c74d348f)), closes [#15](https://github.com/blairham/k8s-rigging/issues/15)
* **engine:** report everything down does in the remove phase ([#17](https://github.com/blairham/k8s-rigging/issues/17)) ([69c1dad](https://github.com/blairham/k8s-rigging/commit/69c1dad1e20f0490d50a14b3f73cdd2c9368a892)), closes [#14](https://github.com/blairham/k8s-rigging/issues/14)

## 0.0.0 (2026-12-23)


### Added

* **apply:** apply a plan as ApplySets, wait for readiness, tear down ([#5](https://github.com/blairham/k8s-rigging/issues/5)) ([bd8a7a1](https://github.com/blairham/k8s-rigging/commit/bd8a7a15f4a8a0656d362336044069e05267f391))
* **cli:** add the k8s-rigging command line and ship it as a formula ([#7](https://github.com/blairham/k8s-rigging/issues/7)) ([762fad7](https://github.com/blairham/k8s-rigging/commit/762fad70de7236c7349d7bd057003a54de3bbb39))
* **engine:** run stacks as a stack-spec engine on an existing cluster ([#6](https://github.com/blairham/k8s-rigging/issues/6)) ([22b96a0](https://github.com/blairham/k8s-rigging/commit/22b96a0fd007612772beceb2d8e172e531fd5180))
* identity, capability and the stack loader ([#2](https://github.com/blairham/k8s-rigging/issues/2)) ([1f07e79](https://github.com/blairham/k8s-rigging/commit/1f07e79b01c279750ca2b2e1498b5ff7045bec4e))
* **render:** plan secrets and render a stack into a complete plan ([#4](https://github.com/blairham/k8s-rigging/issues/4)) ([3075851](https://github.com/blairham/k8s-rigging/commit/30758517e19eb5227e2b91eea5b98985e709f303))
* resolve a stack for one environment, and the port store ([#3](https://github.com/blairham/k8s-rigging/issues/3)) ([1570e16](https://github.com/blairham/k8s-rigging/commit/1570e169357aa3961b7828497b61e99656783857))

## Changelog

All notable changes to k8s-rigging are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.
