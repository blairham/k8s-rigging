# Changelog

## [0.1.1](https://github.com/blairham/k8s-rigging/compare/plugins/k8s-rigging/v0.1.0...plugins/k8s-rigging/v0.1.1) (2026-12-29)


### Fixed

* **apply:** wait for readiness by watching from the applied resourceVersion ([#77](https://github.com/blairham/k8s-rigging/issues/77)) ([18dfd4a](https://github.com/blairham/k8s-rigging/commit/18dfd4a983ea1ce375d8eaa6d4ed00a16d241a19)), closes [#76](https://github.com/blairham/k8s-rigging/issues/76)

## [0.1.0](https://github.com/blairham/k8s-rigging/compare/plugins/k8s-rigging/v0.0.0...plugins/k8s-rigging/v0.1.0) (2026-12-28)


### Added

* honor the model's files, init, sidecars, fsGroup and shell commands; deprecate the kubernetes block forms ([#71](https://github.com/blairham/k8s-rigging/issues/71)) ([d3f4fd9](https://github.com/blairham/k8s-rigging/commit/d3f4fd91ee662e08777ba20fce3d52aeccebfae4)), closes [#68](https://github.com/blairham/k8s-rigging/issues/68)
* **image:** build stack images and push them to the cluster's registry ([#73](https://github.com/blairham/k8s-rigging/issues/73)) ([430f7d9](https://github.com/blairham/k8s-rigging/commit/430f7d9fa5898f42a1aae06362d9735377ec927c)), closes [#69](https://github.com/blairham/k8s-rigging/issues/69)

## 0.0.0 (2026-12-28)


### Added

* k8s-rigging engine plugin (stack/engine/k8s-rigging) ([#67](https://github.com/blairham/k8s-rigging/issues/67)) ([32876a1](https://github.com/blairham/k8s-rigging/commit/32876a1564942dfbeeede271fa35de55d4429284))
