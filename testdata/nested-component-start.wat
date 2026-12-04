(component
  (core module $body (func (export "run") unreachable))
  (core instance $core (instantiate $body))
  (func $run (canon lift (core func $core "run")))

  (component $child
    (import "run" (func $run))
    (start $run))
  (instance $started (instantiate $child (with "run" (func $run))))
  (export "started" (instance $started)))
