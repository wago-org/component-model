(component
  (type $host-type (instance
    (export "double" (func async (param "value" u32) (result u32)))))
  (import "host" (instance $host (type $host-type)))
  (component $bridge
    (alias outer 1 $host-type (type $local-host-type))
    (import "input" (instance $input (type $local-host-type)))
    (export "output" (instance $input)))
  (instance $bridge (instantiate $bridge (with "input" (instance $host))))
  (alias export $bridge "output" (instance $output))
  (export "api" (instance $output)))
