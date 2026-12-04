(component
  (core module $producer
    (memory (export "memory") 1)
    (data (i32.const 16) "hello")
    (data (i32.const 8) "\10\00\00\00\05\00\00\00")
    (func (export "get") (result i32) i32.const 8)
    (func (export "first-byte") (result i32) i32.const 16 i32.load8_u)
  )
  (core module $cleanup
    (import "producer" "memory" (memory 1))
    (func (export "post") (param $result i32)
      local.get $result i32.const 8 i32.ne if unreachable end
      local.get $result i32.load i32.const 88 i32.store8)
  )
  (core instance $data (instantiate $producer))
  (core instance $free (instantiate $cleanup (with "producer" (instance $data))))
  (func (export "get") (result string)
    (canon lift (core func $data "get")
      (memory (core memory $data "memory"))
      (post-return (core func $free "post"))))
  (func (export "first-byte") (result u32)
    (canon lift (core func $data "first-byte")))
)
