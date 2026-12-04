(component
  (import "map-char" (func $map-char (param "value" char) (result char)))
  (core func $lowered (canon lower (func $map-char)))
  (core module $guest
    (func $map-char (import "host" "map-char") (param i32) (result i32))
    (func (export "map-char") (param i32) (result i32)
      local.get 0
      call $map-char))
  (core instance $host (export "map-char" (func $lowered)))
  (core instance $guest (instantiate $guest (with "host" (instance $host))))
  (func (export "through-guest") (param "value" char) (result char)
    (canon lift (core func $guest "map-char")))
  (export "direct" (func $map-char)))
