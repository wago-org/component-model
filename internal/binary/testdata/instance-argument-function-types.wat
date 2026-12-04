(component
  (core module $module
    (func (export "identity") (param i32) (result i32)
      local.get 0))
  (core instance $core (instantiate $module))
  (func $identity (param "value" u32) (result u32)
    (canon lift (core func $core "identity")))
  (instance $provider (export "identity" (func $identity)))
  (component $consumer
    (import "provider" (instance
      (export "identity" (func (param "value" u32) (result u32))))))
  (instance (instantiate $consumer (with "provider" (instance $provider)))))
