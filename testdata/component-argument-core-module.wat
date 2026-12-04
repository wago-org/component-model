(component
  (component $provider
    (core module $code
      (func (export "answer") (result i32) i32.const 42)
    )
    (export "code" (core module $code))
  )
  (component $consumer
    (type $provider-type (component
      (core type $code-type (module
        (export "answer" (func (result i32)))
      ))
      (export "code" (core module (type $code-type)))
    ))
    (import "provider" (component $provider-value (type $provider-type)))
    (instance $provided (instantiate $provider-value))
    (alias export $provided "code" (core module $code))
    (core instance $body (instantiate $code))
    (func (export "answer") (result u32) (canon lift (core func $body "answer")))
  )
  (instance $consumer-instance (instantiate $consumer (with "provider" (component $provider))))
  (alias export $consumer-instance "answer" (func $answer))
  (export "answer" (func $answer))
)
