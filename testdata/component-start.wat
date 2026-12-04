(component
  (core module $state
    (global $phase (mut i32) (i32.const 0))
    (func (export "advance")
      global.get $phase
      i32.const 1
      i32.add
      global.set $phase)
    (func (export "phase") (result i32)
      global.get $phase))
  (core instance $state (instantiate $state))
  (func $advance (canon lift (core func $state "advance")))
  (func $phase (result u32) (canon lift (core func $state "phase")))

  (start $advance)
  (export "phase" (func $phase)))
