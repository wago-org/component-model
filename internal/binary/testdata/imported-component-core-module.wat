(component
  (type $provider (component
    (core type $module (module))
    (export "code" (core module (type $module)))
  ))
  (import "provider" (component $provider-value (type $provider)))
  (instance $provided (instantiate $provider-value))
  (alias export $provided "code" (core module $code))
  (core instance (instantiate $code))
)
