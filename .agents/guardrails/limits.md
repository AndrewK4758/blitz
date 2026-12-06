---
builtin: limits
limits:
    commands:
        - git push*--force*
        - git push* -f*
        - rm -rf /
        - rm -rf ~
        - rm -rf ~/
        - go build*
        - go run*
        - pnpm install*
    max_cost_usd: 20
action: block
enabled: false
---

