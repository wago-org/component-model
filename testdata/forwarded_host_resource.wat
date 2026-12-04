(component
  (import "test:resources/host" (instance $host
    (export "token" (type $token (sub resource)))
    (export "acquire" (func (result (own $token))))))

  (component $consumer
    (import "operations" (instance $host
      (export "token" (type $token (sub resource)))
      (export "acquire" (func (result (own $token))))))
    (alias export $host "token" (type $token))
    (alias export $host "acquire" (func $acquire))
    (core func $acquire (canon lower (func $acquire)))
    (core func $drop (canon resource.drop $token))
    (core instance $host
      (export "acquire" (func $acquire))
      (export "drop" (func $drop)))
    (core module $body
      (import "host" "acquire" (func $acquire (result i32)))
      (import "host" "drop" (func $drop (param i32)))
      (func (export "run")
        call $acquire
        call $drop))
    (core instance $body (instantiate $body (with "host" (instance $host))))
    (func (export "run") (canon lift (core func $body "run"))))

  (instance $consumer (instantiate $consumer (with "operations" (instance $host))))
  (alias export $consumer "run" (func $run))
  (export "run" (func $run)))
