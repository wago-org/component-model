(component
  (core module $implementation
    (func (export "answer") (result i32) i32.const 42)
  )
  (core instance $implementation (instantiate $implementation))
  (func $answer (result u32) (canon lift (core func $implementation "answer")))
  (core func $lowered (canon lower (func $answer)))
  (core module $client
    (import "local" "answer" (func $answer (result i32)))
    (func (export "run") (result i32) call $answer)
    (func (export "ping") (result i32) i32.const 7)
  )
  (core instance $client (instantiate $client
    (with "local" (instance (export "answer" (func $lowered))))
  ))
  (func (export "run") (result u32) (canon lift (core func $client "run")))
  (func (export "ping") (result u32) (canon lift (core func $client "ping")))
)
