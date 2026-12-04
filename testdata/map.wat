(component
  (core module $m
    (memory (export "memory") 1)
    (global $next (mut i32) (i32.const 64))
    (func (export "realloc") (param i32 i32) (param $align i32) (param $size i32) (result i32)
      (local $ptr i32)
      (local.set $ptr (i32.and
        (i32.add (global.get $next) (i32.sub (local.get $align) (i32.const 1)))
        (i32.sub (i32.const 0) (local.get $align))))
      (global.set $next (i32.add (local.get $ptr) (local.get $size)))
      (if (i32.gt_u (global.get $next) (i32.shl (memory.size) (i32.const 16)))
        (then
          (if (i32.eq (memory.grow (i32.sub
              (i32.shr_u (i32.add (global.get $next) (i32.const 65535)) (i32.const 16))
              (memory.size))) (i32.const -1))
            (then unreachable))))
      (local.get $ptr))
    (func (export "echo") (param $ptr i32) (param $len i32) (result i32)
      (i32.store (i32.const 0) (local.get $ptr))
      (i32.store offset=4 (i32.const 0) (local.get $len))
      (i32.const 0))
  )
  (core instance $i (instantiate $m))
  (type $map (map string u32))
  (func (export "echo") (param "entries" $map) (result $map)
    (canon lift (core func $i "echo")
      (memory (core memory $i "memory"))
      (realloc (core func $i "realloc"))))
)
