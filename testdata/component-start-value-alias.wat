(component
  (import "input" (value $input u32))
  (import "increment" (func $increment (param "input" u32) (result u32)))
  (import "observe" (func $observe (param "input" u32)))

  (component $child
    (import "input" (value $input u32))
    (import "increment" (func $increment (param "input" u32) (result u32)))
    (start $increment (value $input) (result (value $output)))
    (export "output" (value $output)))

  (instance $child (instantiate $child
    (with "input" (value $input))
    (with "increment" (func $increment))))
  (alias export $child "output" (value $output))
  (instance $inline (export "value" (value $output)))
  (alias export $inline "value" (value $result))
  (start $observe (value $result)))
