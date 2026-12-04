(component
  (core module $producer (func (export "answer") (result i32) i32.const 42))
  (core instance $producer (instantiate $producer))
  (core instance $group (export "answer" (func $producer "answer")))
  (core module $consumer
    (import "group" "answer" (func $answer (result i32)))
    (func (export "run") (result i32) call $answer))
  (core instance $consumer (instantiate $consumer (with "group" (instance $group))))
  (func (export "run") (result u32) (canon lift (core func $consumer "run"))))
