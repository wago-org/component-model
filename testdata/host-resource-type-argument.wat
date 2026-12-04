(component
  (type $host-type (instance
    (export "item" (type $item (sub resource)))
    (export "make" (func (result (own $item))))))
  (import "host" (instance $host (type $host-type)))
  (alias export $host "item" (type $item))
  (alias export $host "make" (func $make))
  (component $relay
    (import "item" (type $item (sub resource)))
    (alias outer 0 $item (type $item-alias))
    (import "make" (func $make (result (own $item))))
    (component $consumer
      (import "item" (type $item (sub resource)))
      (alias outer 0 $item (type $item-alias))
      (import "make" (func $make (result (own $item))))
      (core func $make (canon lower (func $make)))
      (core func $drop (canon resource.drop $item-alias))
      (core module $body
        (import "host" "make" (func $make (result i32)))
        (import "host" "drop" (func $drop (param i32)))
        (func (export "run") (call $drop (call $make))))
      (core instance $body (instantiate $body
        (with "host" (instance
          (export "make" (func $make))
          (export "drop" (func $drop))))))
      (func (export "run") (canon lift (core func $body "run"))))
    (instance $consumer (instantiate $consumer
      (with "item" (type $item-alias))
      (with "make" (func $make))))
    (alias export $consumer "run" (func $run))
    (export "run" (func $run)))
  (instance $relay (instantiate $relay
    (with "item" (type $item))
    (with "make" (func $make))))
  (alias export $relay "run" (func $run))
  (export "run" (func $run)))
