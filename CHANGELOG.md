## [0.2.1](https://github.com/paulojmdias/lokxy/compare/0.2.0...0.2.1) (2025-03-10)


### Bug Fixes

* avoid output null ([856a52f](https://github.com/paulojmdias/lokxy/commit/856a52fe12269ebe3e61b506b0a3de12d25fc099))
* fix request body for working with multiple goroutines ([f61133b](https://github.com/paulojmdias/lokxy/commit/f61133b260b1bdedbd433d03c1db62cfc7ac7745))
* fix request body for working with multiple goroutines ([#19](https://github.com/paulojmdias/lokxy/issues/19)) ([4d5e76d](https://github.com/paulojmdias/lokxy/commit/4d5e76dc930dfe04cf45944ab51a6cf856e49f82))
* fix tests ([c830a31](https://github.com/paulojmdias/lokxy/commit/c830a3184ff7858d71d6cf549d2638d2c4e58b84))
* improve json unmarshall ([8041829](https://github.com/paulojmdias/lokxy/commit/8041829205035f59ff089ab8a5925d99830ba764))
* improve r.body ([cfc7ed4](https://github.com/paulojmdias/lokxy/commit/cfc7ed43eb7ac7498599246390dfc34ec8e014a2))
* improvements to avoid results being null ([fc53c25](https://github.com/paulojmdias/lokxy/commit/fc53c2538d13aa78cb45c4b6810c24a2e0f802dc))
* remove unneeded else condition ([030e94f](https://github.com/paulojmdias/lokxy/commit/030e94f38e8626f90c69c531ce6422faffcab82a))

# [0.2.0](https://github.com/paulojmdias/lokxy/compare/0.1.2...0.2.0) (2025-03-06)


### Features

* add output version and revision at startup and enable golangci-lint ([#16](https://github.com/paulojmdias/lokxy/issues/16)) ([1e79577](https://github.com/paulojmdias/lokxy/commit/1e795778741b237caa7c78194166c2685e86dcd9)), closes [#10](https://github.com/paulojmdias/lokxy/issues/10) [#12](https://github.com/paulojmdias/lokxy/issues/12)

## [0.10.0](https://github.com/paulojmdias/lokxy/compare/v0.9.0...v0.10.0) (2026-12-29)


### Features

* add support for reload config ([#210](https://github.com/paulojmdias/lokxy/issues/210)) ([b3fd2b8](https://github.com/paulojmdias/lokxy/commit/b3fd2b8c3d86c8d6ad233ba154aff059bfdb6bc9))
* **deps:** bump Go to 1.27.5 ([#280](https://github.com/paulojmdias/lokxy/issues/280)) ([9f663bf](https://github.com/paulojmdias/lokxy/commit/9f663bf50937c1741f38cb3de32e10fb1df702d7))
* **proxy:** retry once when a backend connection fails ([#283](https://github.com/paulojmdias/lokxy/issues/283)) ([0ed3930](https://github.com/paulojmdias/lokxy/commit/0ed393003ac503b6aae3561d4e1488d593402ac1))
* **proxy:** send queries only to backends with matching labels ([#284](https://github.com/paulojmdias/lokxy/issues/284)) ([85f09b5](https://github.com/paulojmdias/lokxy/commit/85f09b5e6ba8d36439271beca59b2c8e2ee8dc05))


### Bug Fixes

* **deps:** bump the gomod group with 2 updates ([#291](https://github.com/paulojmdias/lokxy/issues/291)) ([6a4bba0](https://github.com/paulojmdias/lokxy/commit/6a4bba052787798eba3092d420ccf38fcfd43432))
* env rendering ([#246](https://github.com/paulojmdias/lokxy/issues/246)) ([169c65e](https://github.com/paulojmdias/lokxy/commit/169c65e0120d03727b406ddba89e24e3780193c3))
* **proxy:** close backend tail connections when the client disconnects ([#258](https://github.com/paulojmdias/lokxy/issues/258)) ([169a487](https://github.com/paulojmdias/lokxy/commit/169a4876fa708097993f1b90d299f4b49c96d3c7))
* **proxy:** keep empty metadata on categorized log lines ([#273](https://github.com/paulojmdias/lokxy/issues/273)) ([c90ec1b](https://github.com/paulojmdias/lokxy/commit/c90ec1b13f359ffb8c88cc79205756d7224d6855))
* **proxy:** keep sub-second timestamps in range queries ([#262](https://github.com/paulojmdias/lokxy/issues/262)) ([910904a](https://github.com/paulojmdias/lokxy/commit/910904a7ecc73db52c21b7c23d1fe77f394cce62))
* **proxy:** return empty lists instead of null ([#268](https://github.com/paulojmdias/lokxy/issues/268)) ([4fb3c9e](https://github.com/paulojmdias/lokxy/commit/4fb3c9e56355aa94a20dca0987abd06317958f41))
* **proxy:** send JSON responses as application/json ([#264](https://github.com/paulojmdias/lokxy/issues/264)) ([8aea1ee](https://github.com/paulojmdias/lokxy/commit/8aea1ee77f8a5b497b6f5d35a44ad0fdf83ebb2a))
* **tracing:** preserve websocket hijacking ([#231](https://github.com/paulojmdias/lokxy/issues/231)) ([47fc146](https://github.com/paulojmdias/lokxy/commit/47fc146a962215fe57268495a1908b839964e0ca))

## [0.1.2](https://github.com/paulojmdias/lokxy/compare/0.1.1...0.1.2) (2024-10-14)


### Bug Fixes

* fix docker build action ([#3](https://github.com/paulojmdias/lokxy/issues/3)) ([8d75c29](https://github.com/paulojmdias/lokxy/commit/8d75c295573e79c775221960a5f3f58f01aff08b))

## [0.1.1](https://github.com/paulojmdias/lokxy/compare/0.1.0...0.1.1) (2024-10-14)


### Bug Fixes

* fix docker build ([#2](https://github.com/paulojmdias/lokxy/issues/2)) ([f548916](https://github.com/paulojmdias/lokxy/commit/f54891619159b2ed984ec3968dbe49ad8c75f669))

# [0.1.0](https://github.com/paulojmdias/lokxy/compare/0.0.1...0.1.0) (2024-10-14)


### Bug Fixes

* fix imports ([3b45798](https://github.com/paulojmdias/lokxy/commit/3b45798b77848f3ec5b2860df7b540b32d8e8bfc))


### Features

* Initial Release ([b295b34](https://github.com/paulojmdias/lokxy/commit/b295b349b9b737b2c073f6dc496d6618e24287d5))
* Initial Release ([#1](https://github.com/paulojmdias/lokxy/issues/1)) ([5e2b10d](https://github.com/paulojmdias/lokxy/commit/5e2b10d8c75773abc10495c14b77b9bc54dba9ca))
