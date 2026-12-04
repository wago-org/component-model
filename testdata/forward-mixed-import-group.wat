(component
  (core module $producer
    (type $answer (func (result i32)))
    (func $answer (export "answer") (type $answer) i32.const 7)
    (table (export "table") 1 2 funcref)
    (elem (i32.const 0) $answer)
    (memory (export "memory") 1)
    (global (export "state") (mut i32) (i32.const 0))
    (tag $tag (export "tag") (param i32))
    (func (export "throw") i32.const 11 throw $tag)
    (func (export "read") (result i32)
      i32.const 0
      i32.load
      global.get 0
      i32.add
      table.size 0
      i32.add))
  (core instance $producer (instantiate $producer))
  (core instance $group
    (export "func" (func $producer "answer"))
    (export "throw" (func $producer "throw"))
    (export "refs" (table $producer "table"))
    (export "data" (memory $producer "memory"))
    (export "counter" (global $producer "state"))
    (export "exception" (tag $producer "tag")))
  (core module $consumer
    (type $answer (func (result i32)))
    (import "group" "func" (func $answer (type $answer)))
    (import "group" "throw" (func $throw))
    (import "group" "refs" (table 1 2 funcref))
    (import "group" "data" (memory 1))
    (import "group" "counter" (global (mut i32)))
    (import "group" "exception" (tag $tag (param i32)))
    (func (export "run") (result i32)
      i32.const 0
      i32.const 0
      call_indirect (type $answer)
      i32.store
      call $answer
      global.set 0
      ref.null func
      i32.const 1
      table.grow 0
      drop
      block $caught (result i32)
        try_table (result i32) (catch $tag $caught)
          call $throw
          unreachable
        end
      end))
  (core instance $consumer (instantiate $consumer (with "group" (instance $group))))
  (func (export "run") (result u32) (canon lift (core func $consumer "run")))
  (func (export "read") (result u32) (canon lift (core func $producer "read"))))
