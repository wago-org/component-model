(component
  (core func $return (canon task.return (result u32)))
  (core module $entry
    (func (export "start") (result i32)
      i32.const 1)) ;; YIELD
  (core module $callbacks
    (import "task" "return" (func $return (param i32)))
    (func (export "resume") (param i32 i32 i32) (result i32)
      i32.const 42
      call $return
      i32.const 0)) ;; EXIT
  (core instance $task (instantiate $entry))
  (core instance $handler (instantiate $callbacks (with "task" (instance (export "return" (func $return))))))
  (func (export "exercise") async (result u32)
    (canon lift (core func $task "start") async (callback (core func $handler "resume"))))
)
