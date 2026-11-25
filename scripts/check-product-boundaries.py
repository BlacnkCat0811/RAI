#!/usr/bin/env python3
"""Fail closed on client capabilities that the RAI product contract forbids.

This is a source-level guard, not a substitute for runtime permission review.
It keeps the read-only HealthKit, no-notification and active-only product
boundaries visible in every local gate. WorkoutKit (decided 2026-11-18) may
only appear in ios/RAI/App/Watch/, where the App opens guided workouts in the
Apple Watch Workout app and reads HKWorkout.workoutPlan. WorkoutScheduler
(watch calendar scheduling, admitted 2026-11-25 by the training watch-sync
design with its own authorization) is likewise confined to ios/RAI/App/Watch/;
the name may not appear anywhere else, comments included.
"""
from pathlib import Path
import sys

root = Path(__file__).resolve().parent.parent
files = [p for base in (root / "ios/RAI/App", root / "ios/RAI/Sources")
         if base.exists() for p in base.rglob("*.swift")]
problems = []
watch_dir = root / "ios/RAI/App/Watch"
for p in files:
    rel = p.relative_to(root)
    text = p.read_text(errors="replace")
    if "import WorkoutKit" in text and watch_dir not in p.parents:
        problems.append(f"{rel}: WorkoutKit is only allowed in ios/RAI/App/Watch/")
    in_watch = watch_dir in p.parents
    for pat in ("HKHealthStore().save", "saveObject(", "deleteObject(",
                "WKWorkoutScheduler", "WorkoutScheduler",
                "UNUserNotificationCenter", "import UserNotifications",
                "channel=candidate", "/candidate"):
        if pat == "WorkoutScheduler" and in_watch:
            continue
        if pat in text:
            problems.append(f"{rel}: forbidden client API {pat!r}")
    for line in text.splitlines():
        s = line.strip()
        if "requestAuthorization(toShare:" in s and "toShare: []" not in s:
            problems.append(f"{rel}: HealthKit authorization must be read-only: {s}")
if problems:
    print("PRODUCT BOUNDARY FAIL")
    print("\n".join(problems))
    sys.exit(1)
print(f"PRODUCT BOUNDARY PASS files={len(files)} readOnlyHealthKit=true workoutKitOnlyInWatch=true workoutSchedulerOnlyInWatch=true notifications=false candidateAccess=false")
