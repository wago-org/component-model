(component
  (import "input" (value $input u32))
  (import "observe" (func $observe (param "input" u32)))

  (component $child
    (import "input" (value $input u32))
    (instance $inner (export "value" (value $input)))
    (alias export $inner "value" (value $value))
    (instance $outer (export "value" (value $value)))
    (export "output" (instance $outer)))

  (instance $child (instantiate $child (with "input" (value $input))))
  (alias export $child "output" (instance $outer))
  (alias export $outer "value" (value $result))
  (start $observe (value $result)))
