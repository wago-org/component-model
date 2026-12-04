(component
  (import "adjust" (func $adjust (param "value" s8) (result s8)))
  (import "transform" (func $transform (param "data" (list u8)) (result (list u8))))
  (import "notify" (func $notify async (param "value" u32)))
  (export "adjust" (func $adjust))
  (export "transform" (func $transform))
  (export "notify" (func $notify)))
