(component
  (type $payload (record (field "value" u32)))
  (type $api (instance
    (alias outer 1 $payload (type $payload))
    (export "payload" (type $public-payload (eq $payload)))
    (export "item" (type $item (sub resource)))
    (export "make" (func (param "input" $public-payload) (result (own $item))))))
  (component
    (alias outer 1 $api (type $api))
    (import "api" (instance (type $api)))))
