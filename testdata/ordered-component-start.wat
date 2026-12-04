(component
  (import "mark" (func $mark (param "phase" u32)))

  (component $child
    (import "mark" (func $mark (param "phase" u32)))
    (core func $mark-core (canon lower (func $mark)))
    (core instance $host (export "mark" (func $mark-core)))
    (core module $body
      (import "host" "mark" (func $mark (param i32)))
      (func $start i32.const 1 call $mark)
      (start $start))
    (core instance (instantiate $body (with "host" (instance $host)))))

  (core func $mark-core (canon lower (func $mark)))
  (core instance $host (export "mark" (func $mark-core)))
  (instance (instantiate $child (with "mark" (func $mark))))

  (core module $body
    (import "host" "mark" (func $mark (param i32)))
    (func (export "init") i32.const 2 call $mark))
  (core instance $body (instantiate $body (with "host" (instance $host))))
  (func $init (canon lift (core func $body "init")))
  (start $init)

  (core module $later
    (import "host" "mark" (func $mark (param i32)))
    (func $start i32.const 3 call $mark)
    (start $start))
  (core instance (instantiate $later (with "host" (instance $host))))
  (instance (instantiate $child (with "mark" (func $mark)))))
