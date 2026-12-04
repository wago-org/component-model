(component
  (type $host-type (instance
    (export "double" (func async (param "value" u32) (result u32)))))
  (import "host" (instance $host (type $host-type)))
  (component $bridge
    (alias outer 1 $host-type (type $local-host-type))
    (import "input" (instance $input (type $local-host-type)))
    (export "output" (instance $input)))
  (instance $bridge (instantiate $bridge (with "input" (instance $host))))
  (alias export $bridge "output" (instance $output))
  (export "api" (instance $output))
  (component $consumer
    (alias outer 1 $host-type (type $local-host-type))
    (import "api" (instance $api (type $local-host-type)))
    (alias export $api "double" (func $double))
    (core module $mem (memory (export "mem") 1))
    (core instance $mem (instantiate $mem))
    (core func $double (canon lower (func $double) async (memory (core memory $mem "mem"))))
    (core func $set-new (canon waitable-set.new))
    (core func $join (canon waitable.join))
    (core func $wait (canon waitable-set.wait (memory (core memory $mem "mem"))))
    (core func $subtask-cancel (canon subtask.cancel async))
    (core func $subtask-drop (canon subtask.drop))
    (core func $set-drop (canon waitable-set.drop))
    (core module $body
      (import "host" "double" (func $double (param i32 i32) (result i32)))
      (import "host" "set-new" (func $set-new (result i32)))
      (import "host" "join" (func $join (param i32 i32)))
      (import "host" "wait" (func $wait (param i32 i32) (result i32)))
      (import "host" "subtask-cancel" (func $subtask-cancel (param i32) (result i32)))
      (import "host" "subtask-drop" (func $subtask-drop (param i32)))
      (import "host" "set-drop" (func $set-drop (param i32)))
      (import "memory" "mem" (memory 1))
      (func (export "run") (param i32) (result i32)
        local.get 0
        i32.const 0
        call $double
        i32.const 2
        i32.ne
        if unreachable end
        i32.const 0
        i32.load)
      (func (export "run-deferred") (param i32) (result i32)
        (local $subtask i32) (local $set i32)
        local.get 0
        i32.const 0
        call $double
        local.tee $subtask
        i32.const 2
        i32.eq
        if
          i32.const 0
          i32.load
          return
        end
        local.get $subtask
        i32.const 15
        i32.and
        i32.const 1
        i32.ne
        if unreachable end
        (local.set $subtask (i32.shr_u (local.get $subtask) (i32.const 4)))
        (local.set $set (call $set-new))
        (call $join (local.get $subtask) (local.get $set))
        (drop (call $wait (local.get $set) (i32.const 8)))
        (call $subtask-drop (local.get $subtask))
        (call $set-drop (local.get $set))
        i32.const 0
        i32.load)
      (func (export "run-cancel") (param i32) (result i32)
        (local $subtask i32) (local $set i32)
        (local.set $subtask (call $double (local.get 0) (i32.const 0)))
        (if (i32.ne (i32.and (local.get $subtask) (i32.const 15)) (i32.const 1))
          (then unreachable))
        (local.set $subtask (i32.shr_u (local.get $subtask) (i32.const 4)))
        (if (i32.ne (call $subtask-cancel (local.get $subtask)) (i32.const -1))
          (then unreachable))
        (local.set $set (call $set-new))
        (call $join (local.get $subtask) (local.get $set))
        (if (i32.ne (call $wait (local.get $set) (i32.const 8)) (i32.const 1))
          (then unreachable))
        (call $subtask-drop (local.get $subtask))
        (call $set-drop (local.get $set))
        (i32.load (i32.const 12))))
    (core instance $body (instantiate $body
      (with "host" (instance
        (export "double" (func $double))
        (export "set-new" (func $set-new))
        (export "join" (func $join))
        (export "wait" (func $wait))
        (export "subtask-cancel" (func $subtask-cancel))
        (export "subtask-drop" (func $subtask-drop))
        (export "set-drop" (func $set-drop))))
      (with "memory" (instance $mem))))
    (func (export "run") (param "value" u32) (result u32)
      (canon lift (core func $body "run")))
    (func (export "run-deferred") async (param "value" u32) (result u32)
      (canon lift (core func $body "run-deferred")))
    (func (export "run-cancel") async (param "value" u32) (result u32)
      (canon lift (core func $body "run-cancel"))))
  (instance $consumer (instantiate $consumer (with "api" (instance $output))))
  (alias export $consumer "run" (func $run))
  (alias export $consumer "run-deferred" (func $run-deferred))
  (alias export $consumer "run-cancel" (func $run-cancel))
  (export "run" (func $run))
  (export "run-deferred" (func $run-deferred))
  (export "run-cancel" (func $run-cancel)))
