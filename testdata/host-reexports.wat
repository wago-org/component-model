(component
  (import "host" (instance $host
    (export "item" (type $item (sub resource)))
    (export "make" (func (result (own $item))))
    (export "inspect" (func (param "item" (borrow $item)) (result u32)))
    (export "increment" (func (param "value" u32) (result u32)))
    (export "text" (instance
      (export "join" (func (param "left" string) (param "right" string) (result string)))))))
  (import "external" (func $direct (param "value" u32) (result u32)))
  (export "direct" (func $direct))
  (alias export $host "increment" (func $increment))
  (export "increment" (func $increment))
  (export "api" (instance $host)))
