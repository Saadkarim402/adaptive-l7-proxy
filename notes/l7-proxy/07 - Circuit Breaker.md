# 07 - Circuit Breaker (`internal/breaker`)

Back to [[README]] · Related: [[01 - System Overview]] · [[04 - Load Balancer & Pool]]

## State Machine & The Peek-vs-Transition Recovery Path

```mermaid
stateDiagram-v2
    [*] --> Closed
    Closed --> Open: "5 consec fails OR >=50% over 20 reqs"
    Open --> HalfOpen: "Allow() after OpenFor (1 CAS winner)"
    HalfOpen --> Closed: "3 consecutive probe successes"
    HalfOpen --> Open: "Any probe fails (2x cooldown, cap MaxOpenFor)"
```

## Why `State()` Peeks Without Mutating
- **S4 (`Pool.Eligible`)** needs to know if an `Open` backend's cooldown has expired, **without** consuming a probe slot or firing a transition metric.
- So `State()` returns `HalfOpen` once `now >= openedAt + openFor` using pure atomic loads (zero writes).
- **S6 (`Pool.Admit` → `Breaker.Allow()`)** performs the real `Open -> HalfOpen` CAS (exactly 1 winner emits `Transition(Open, HalfOpen)`) and acquires the probe slot (`HalfOpenProbes`).

---

## My Takeaways / Questions
- 
