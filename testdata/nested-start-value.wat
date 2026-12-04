(component
  (import "input" (value $input string))
  (import "transform" (func $transform (param "input" string) (result string)))
  (import "observe" (func $observe (param "input" string)))

  (component $child
    (import "input" (value $value string))
    (import "observe" (func $observe (param "input" string)))
    (start $observe (value $value)))

  (start $transform (value $input) (result (value $output)))
  (instance (instantiate $child
    (with "input" (value $output))
    (with "observe" (func $observe)))))
