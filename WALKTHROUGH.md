# Walkthrough: check I understand it

Answer these without looking at the code. Then check against the code and the running demo.

1. Set the load to 3,000 rps and click "Start load". On the Blue-green tab click "Flip to candidate". On the Canary tab turn on "5% candidate errors" and wait 30 s. Then turn it off and click "Start canary" straight away. What do the status pill, the ladder and the event log show over the next 15 seconds, and why?
2. On the A/B tab set pA and pB both to 0.10 with "Peeking" off, run the load at 600 rps and click "Start test". Suppose the status reaches "done" and the badge says "No difference". You now click "Peeking". Can the badge change? If it can, what must have happened during the run, and what do z, p and the confidence-interval line show after the click?
3. With the load at 3,000 rps, click "Start canary" and wait until the ladder lights 5 %. In the user inspector, type `u00042` and click "Visit 10 times". What do the weight and variant fields show, what do you expect the ten chips to show, and how do you explain the two together?
