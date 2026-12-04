(component
  (component $child
    (core module $body
      (func (export "value") (result i32)
        i32.const 42))
    (core instance $body (instantiate $body))
    (func $value (export "value") (result u32)
      (canon lift (core func $body "value")))
    (instance $inner (export "value" (func $value)))
    (export "inner" (instance $inner)))
  (instance $child (instantiate $child))
  (component $forward
    (import "call" (func $call (result u32)))
    (export $value "value" (func $call))
    (export "again" (func $value)))
  (instance $proxy
    (instantiate $forward (with "call" (func $child "value"))))
  (instance $second-proxy
    (instantiate $forward (with "call" (func $proxy "again"))))
  (export "forwarded" (func $second-proxy "again"))
  (instance $group (export "value" (func $child "value")))
  (instance $api
    (export "value" (func $child "value"))
    (export "child" (instance $child))
    (export "group" (instance $group))
    (export "proxy" (instance $proxy)))
  (export "api" (instance $api)))
