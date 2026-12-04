(component
  (core func $return (canon task.return))
  (core module $implementation
    (import "" "return" (func $return))
    (func (export "answer") call $return)
  )
  (core instance $implementation (instantiate $implementation
    (with "" (instance (export "return" (func $return))))
  ))
  (type $async (func async))
  (func $answer (type $async) (canon lift (core func $implementation "answer") async))
  (instance $local (export "answer" (func $answer)))
  (alias export $local "answer" (func $aliased-answer))
  (export $exported-answer "answer" (func $aliased-answer))
  (core func $lowered (canon lower (func $exported-answer) async))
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
