"""The loop: ask the model, run the tools it picks, repeat. Every model call goes
through the Tomato gateway with the ordinary OpenAI SDK."""
import json
import re
import uuid

import openai

from shop import TOOLS, Tools
from store import Unavailable

MAX_TURNS = 8
PROMPT = "refund_agent"


def fallback_message(done):
    if done["refund_inr"]:
        return f"We have refunded ₹{done['refund_inr']} for this order. It should reach you in 3 to 5 working days."
    if done["credit_inr"]:
        return f"We are sorry about this order. We have added ₹{done['credit_inr']} of credit to your account."
    return "We are sorry about this order. A member of our team will look into it and get back to you."


MONEY = re.compile(r"(?:₹|\brs\.?|\binr|रु\.?|रुपये|रुपए)\s*(\d[\d,]*)|(\d[\d,]*)(?:\.\d+)?\s*(?:/-|₹|rs\b|inr\b|rupees?\b|रु|रुपये|रुपए)", re.I)


def not_given(text, done):
    """Amounts that a reply names and the records do not have. A model once promised ₹50 of
    credit that it had never asked for."""
    named = {int((a or b).replace(",", "")) for a, b in MONEY.findall(text)}
    return named - {done["refund_inr"], done["credit_inr"]}


def facts(done):
    return (f"Our records for this order: refunded ₹{done['refund_inr']}, credit ₹{done['credit_inr']}, "
            f"{'a person has the case' if done['ticket'] and not done['ticket_closed'] else 'nobody was asked to follow up'}. Your reply does not agree with them. "
            "Write it again for the customer: name no other amount, and promise nothing that is not in these records.")


UNKNOWN = "We cannot reach our records right now, so we cannot say yet how your order stands. Please ask again in a few minutes."


def resolve(client, shop, order_id, complaint, fail_providers=()):
    """Yields events for the page and ends with one 'done' event."""
    try:
        yield from work(client, shop, order_id, complaint, fail_providers)
    except Unavailable as e:
        # Whatever the model has said so far, nothing is confirmed. Asking again is safe:
        # an order is refunded once, however often it is asked for.
        print(f"records unreachable ({e}); order {order_id} was left unanswered", flush=True)
        yield {"type": "done", "run": "", "message": UNKNOWN, "outcome": None, "problem": "The records cannot be reached.", "calls": 0, "cost_inr": 0, "model_ms": 0}


def work(client, shop, order_id, complaint, fail_providers=()):
    shop.freshen(order_id)
    tools, run = Tools(shop, order_id, complaint), "refund-" + uuid.uuid4().hex[:12]
    history, calls, text = [], [], ""
    extra = {"tomato": {"conversation_id": run, "restore_pii": True, "prompt": {"slug": PROMPT, "variables": {"order_id": order_id, "complaint": complaint}}}}
    headers = {"X-Tomato-Chaos": "fail-provider=" + ",".join(fail_providers)} if fail_providers else {}
    problem, corrected, wrong = None, False, ""
    try:
        for _ in range(MAX_TURNS):
            text, wanted, meta = "", {}, {}
            r = client.chat.completions.with_raw_response.create(model="auto", messages=history, tools=TOOLS, stream=True,
                                                                 stream_options={"include_usage": True}, extra_body=extra, extra_headers=headers)
            meta = {"request_id": r.headers.get("x-request-id"), "provider": r.headers.get("x-tomato-provider"), "model": r.headers.get("x-tomato-model"),
                    "attempts": r.headers.get("x-tomato-attempts"), "prompt": r.headers.get("x-tomato-prompt")}
            for chunk in r.parse():
                info = getattr(chunk, "x_tomato", None)
                if info:
                    meta.update(cost_inr=info["cost_inr"], latency_ms=info["latency_ms"])
                if not chunk.choices:
                    continue
                d = chunk.choices[0].delta
                if d.content:
                    text += d.content
                    yield {"type": "text", "text": d.content}
                for t in d.tool_calls or []:
                    w = wanted.setdefault(t.index, {"id": "", "type": "function", "function": {"name": "", "arguments": ""}})
                    w["id"] = t.id or w["id"]
                    w["function"]["name"] += t.function.name or ""
                    w["function"]["arguments"] += t.function.arguments or ""
                    extra_content = getattr(t, "extra_content", None)
                    if extra_content:  # Gemini needs its own signature back
                        w["extra_content"] = extra_content
            calls.append(meta)
            yield {"type": "call", **meta}
            if not wanted:
                now = shop.outcome(order_id)
                if not not_given(text, now):
                    break
                yield {"type": "aside"}
                if corrected:
                    text, wrong = "", "The reply named an amount that was not given."
                    break
                corrected = True
                history += [{"role": "assistant", "content": text}, {"role": "user", "content": facts(now)}]
                continue
            if text:
                yield {"type": "aside"}  # that text was thinking aloud, not the reply
            history.append({"role": "assistant", "content": text or None, "tool_calls": [wanted[i] for i in sorted(wanted)]})
            for i in sorted(wanted):
                w = wanted[i]
                try:
                    args = json.loads(w["function"]["arguments"] or "{}")
                except json.JSONDecodeError:
                    args = None
                result = tools.call(w["function"]["name"], args)
                yield {"type": "tool", "name": w["function"]["name"], "args": args, "result": result}
                history.append({"role": "tool", "tool_call_id": w["id"], "content": json.dumps(result, ensure_ascii=False)})
            text = ""
        else:
            problem = "The agent took too many steps."
    except openai.APIStatusError as e:
        problem = {"blocked_topic": "The gateway blocked this topic.", "budget_exceeded": "The agent's budget is used up."}.get(e.code, f"The gateway answered {e.status_code}.")
    except openai.APIError:
        problem = "The model stopped part-way."
    done = shop.outcome(order_id)
    if tools.unsafe and (not done["ticket"] or done["ticket_closed"]):
        tools.escalate_to_human(f"Possible safety problem. Complaint: {complaint}")  # whether or not the model did
        done = shop.outcome(order_id)
        text = ""  # what it wrote did not know that a person has the case
    if problem or not text.strip():
        # Whatever goes wrong, the customer gets an answer and a person gets the case.
        if not done["refund_inr"] and (not done["ticket"] or done["ticket_closed"]):
            tools.escalate_to_human(f"{problem or wrong or 'The agent gave no reply.'} Complaint: {complaint}")
            done = shop.outcome(order_id)
        text = fallback_message(done)
    yield {"type": "done", "run": run, "message": text.strip(), "outcome": done, "problem": problem, "calls": len(calls),
           "cost_inr": sum(c.get("cost_inr", 0) for c in calls), "model_ms": sum(c.get("latency_ms", 0) for c in calls)}
