(component
  (type $offset (record (field "x" u32) (field "y" u32)))
  (type $point (record (field "origin" $offset) (field "weight" u32)))
  (import "host" (instance $host
    (alias outer 1 $point (type $point))
    (export "point" (type $exported-point (eq $point)))
    (export "score" (func (param "point" $exported-point) (result u32)))))

  (alias export $host "score" (func $score))
  (core func $score (canon lower (func $score)))
  (core module $body
    (import "host" "score" (func $score (param i32 i32 i32) (result i32)))
    (func (export "run") (result i32)
      (call $score (i32.const 5) (i32.const 7) (i32.const 30))))
  (core instance $host-functions (export "score" (func $score)))
  (core instance $body (instantiate $body (with "host" (instance $host-functions))))
  (func (export "run") (result u32) (canon lift (core func $body "run"))))
