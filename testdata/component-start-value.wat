(component
  (import "input" (value $input u32))
  (import "step" (func $step (param "input" u32) (result u32)))
  (start $step (value $input) (result (value $output)))
  (export "output" (value $output)))
