(component
  (core module $m
    (func (export "sum") (param i32 i32 i32) (result i32)
      local.get 0
      local.get 1
      i32.add
      local.get 2
      i32.add))
  (core instance $i (instantiate $m))
  (type $sum (func
    (param "values" (list u16 3))
    (result u32)))
  (func (export "sum") (type $sum)
    (canon lift (core func $i "sum"))))
