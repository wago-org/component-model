(component
  (import "body" (core module $body (export "f" (func))))
  (core instance $instance (instantiate $body))
  (func (export "run") (canon lift (core func $instance "f"))))
