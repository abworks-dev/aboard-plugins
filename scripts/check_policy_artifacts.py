"""Validate T024 offline restriction-policy artifacts and synthetic cases."""
import hashlib
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
INPUT = ROOT / "strategies/t024-policy-input.json"
ALLOWED_FIELDS = {"title", "status", "assignee"}
FAIL_CLOSED = {"missing", "timeout", "unauthorized", "revoked", "disconnected", "expired", "unknown-field"}


def load(path):
    return json.loads(path.read_bytes())


def require(condition, message):
    if not condition:
        raise ValueError(message)


def validate_strategy(strategy):
    require(strategy["kind"] == "offline-restriction-policy", "wrong strategy kind")
    require(strategy["contract"] == "host.policy.restriction.v1", "wrong strategy contract")
    require(strategy["scope"] == "workspace", "strategy widened scope")
    require(strategy["response"]["policy"] == "privacy.mask", "unexpected policy")
    require(strategy["response"]["effect"] == "retain", "strategy may dispatch or approve")
    hidden = strategy["response"]["hide"]
    require(hidden and set(hidden) <= ALLOWED_FIELDS, "strategy hides unknown field")
    require(set(strategy["failClosed"]) == FAIL_CLOSED, "fail-closed cases incomplete")
    authority = strategy["authority"]
    require(all(not authority[key] for key in ("canGrant", "canApprove", "canIssueCredentials", "canReadDatabase", "canStartIdentityService")), "strategy gained authority")
    require(authority["network"] == "disabled", "strategy network is enabled")


def evaluate(strategy, event, fields):
    if event in FAIL_CLOSED:
        return {"state": "deny", "fields": []}
    if event == "review":
        return {"state": "review", "fields": []}
    hidden = set(strategy["response"]["hide"])
    return {"state": "retain", "fields": [field for field in fields if field not in hidden]}


def main():
    data = load(INPUT)
    require(data["synthetic"] is True, "T024 input must be synthetic")
    require(data["context"]["scope"] == "workspace", "input scope widened")
    require(data["context"]["action"] == "tasks.summary", "unexpected action")
    require(set(data["fields"]) == ALLOWED_FIELDS, "input fields drifted")
    strategies = {}
    for relative in data["strategies"]:
        path = ROOT / relative
        strategy = load(path)
        validate_strategy(strategy)
        require(strategy["id"] not in strategies, "duplicate strategy identity")
        strategies[strategy["id"]] = strategy
    require(len(strategies) == 2, "T024 requires two strategies")
    for case in data["cases"]:
        strategy = strategies.get(case["strategy"])
        actual = {"state": "deny", "fields": []} if strategy is None else evaluate(strategy, case["event"], data["fields"])
        require(actual == case["expected"], (case["name"], actual, case["expected"]))
    rows = []
    for relative in data["strategies"] + ["strategies/t024-policy-input.json"]:
        raw = (ROOT / relative).read_bytes()
        rows.append(f"{hashlib.sha256(raw).hexdigest()}  {relative}")
    print(f"T024 policy artifacts passed strategies={len(strategies)} cases={len(data['cases'])}")
    print("\n".join(rows))


if __name__ == "__main__":
    main()
