(component
  (import "item" (type $item (sub resource)))
  (type $api-type (instance
    (alias outer 1 $item (type $item))
    (export "item" (type $public-item (eq $item)))
    (export "make" (func async (result (own $public-item))))))
  (component
    (alias outer 1 $api-type (type $api-type))))
