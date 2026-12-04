(component
  (import "store" (instance $store
    (export "item" (type $item (sub resource)))
    (export "make" (func (result (own $item))))))
  (alias export $store "item" (type $item))
  (type $check (func (param "item" (borrow $item))))
  (import "ops" (instance $ops
    (export "nested" (instance
      (alias outer 2 $item (type $item))
      (export "item" (type (eq $item)))
      (alias outer 2 $check (type $check))
      (export "check" (func (type $check)))))))
  (alias export $ops "nested" (instance $nested))
  (alias export $nested "item" (type $nested-item))
  (core func $make (canon lower (func $store "make")))
  (core func $check (canon lower (func $nested "check")))
  (core func $drop (canon resource.drop $nested-item))
  (core module $body
    (import "host" "make" (func $make (result i32)))
    (import "host" "check" (func $check (param i32)))
    (import "host" "drop" (func $drop (param i32)))
    (func (export "run")
      (local $item i32)
      (local.set $item (call $make))
      (call $check (local.get $item))
      (call $drop (local.get $item))))
  (core instance $imports
    (export "make" (func $make))
    (export "check" (func $check))
    (export "drop" (func $drop)))
  (core instance $body (instantiate $body (with "host" (instance $imports))))
  (func (export "run") (canon lift (core func $body "run"))))
