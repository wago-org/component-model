(component
  (import "test:context/host" (instance $host
    (export "wait" (func))))

  (component $provider
    (import "operations" (instance $host
      (export "wait" (func))))
    (alias export $host "wait" (func $wait))
    (core func $wait (canon lower (func $wait)))
    (core module $body
      (import "host" "wait" (func $wait))
      (func (export "forward") (param i32) (result i32)
        call $wait
        local.get 0))
    (core instance $host (export "wait" (func $wait)))
    (core instance $body (instantiate $body (with "host" (instance $host))))
    (func (export "forward") (param "value" u32) (result u32)
      (canon lift (core func $body "forward"))))

  (component $consumer
    (import "forward" (func $forward (param "value" u32) (result u32)))
    (core func $forward (canon lower (func $forward)))
    (core instance $provider (export "forward" (func $forward)))
    (core module $body
      (import "provider" "forward" (func $forward (param i32) (result i32)))
      (func (export "run") (result i32)
        i32.const 7
        call $forward))
    (core instance $body (instantiate $body (with "provider" (instance $provider))))
    (func (export "run") (result u32) (canon lift (core func $body "run"))))

  (instance $provider (instantiate $provider (with "operations" (instance $host))))
  (alias export $provider "forward" (func $forward))
  (instance $consumer (instantiate $consumer (with "forward" (func $forward))))
  (alias export $consumer "run" (func $run))
  (export "run" (func $run)))
