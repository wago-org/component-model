(component
  (import "host" (instance $host
    (export "item" (type $item (sub resource)))
    (export "read" (func async (param "item" (borrow $item)) (result u32)))))
  (export "api" (instance $host)))
