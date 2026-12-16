"""Route explicit personal planning questions to the authorized read tools."""

import asyncio
from datetime import date, datetime, timedelta
import json
import os
import re
import unicodedata
from zoneinfo import ZoneInfo

PRIVATE_PREFIX = "[Emily private]\n"


def route(prompt, today=None):
    question = prompt.rsplit("\nNova pergunta: ", 1)[-1]
    text = unicodedata.normalize("NFKD", question.casefold())
    text = "".join(c for c in text if not unicodedata.combining(c))
    calendar = bool(re.search(r"\b(minha agenda|meus compromissos|tenho (reuniao|compromisso)|na agenda)\b", text))
    tasks = bool(re.search(r"\b(minhas tarefas|meus lembretes|tarefas pendentes|meus afazeres)\b", text))
    if re.search(r"\b(o que|algo|alguma coisa)\s+(eu )?(tenho|preciso)\b|\btem algo (para|pra) (eu )?fazer\b", text):
        calendar = tasks = True
    if not (calendar or tasks):
        return None
    tz = os.getenv("EMILY_VOICE_TIMEZONE")
    today = today or (datetime.now(ZoneInfo(tz)).date() if tz else date.today())
    start = end = today
    dated = True
    if re.search(r"\b(esta|essa|nessa|nesta|proxima) semana\b|semana (que vem|passada)", text):
        start = today - timedelta(days=today.weekday())
        if "proxima semana" in text or "semana que vem" in text:
            start += timedelta(days=7)
        elif "semana passada" in text:
            start -= timedelta(days=7)
        end = start + timedelta(days=6)
    elif match := re.search(r"\b\d{4}-\d{2}-\d{2}\b", text):
        start = end = date.fromisoformat(match[0])
    elif re.search(r"\bamanha\b", text):
        start = end = today + timedelta(days=1)
    elif re.search(r"\bontem\b", text):
        start = end = today - timedelta(days=1)
    else:
        dated = "hoje" in text
    return calendar, tasks, start, end, dated


async def read_sources(session, request):
    calendar, tasks, start, end, dated = request

    async def call(name, arguments, key):
        result = await session.call_tool(name, arguments)
        if result.is_error:
            return None
        try:
            data = json.loads(next(part.text for part in result.content if part.type == "text"))
            rows = data[key]
            if isinstance(rows, list) and all(isinstance(row, dict) for row in rows):
                return rows, bool(data.get("has_more"))
        except (KeyError, StopIteration, TypeError, ValueError):
            pass
        return None

    operations = {}
    if calendar:
        operations["agenda"] = call("emily_calendar", {"day": str(start), "end_day": str(end)}, "events")
    if tasks:
        operations["tarefas"] = call("emily_tasks", {}, "tasks")
    results = await asyncio.gather(*operations.values(), return_exceptions=True)
    summaries = []
    for name, result in zip(operations, results):
        if result is None or isinstance(result, Exception):
            summaries.append(f"Não consegui consultar {'a agenda' if name == 'agenda' else 'as tarefas'}.")
            continue
        rows, more = result
        if name == "agenda":
            details = [event_summary(row) for row in rows[:3]]
            empty = "Agenda sem compromissos no período."
        else:
            due = [r for r in rows if not dated or start <= task_day(r.get("due_at")) <= end]
            details = [str(row.get("title") or "Sem título")[:100] for row in due[:3]]
            undated = sum(not row.get("due_at") for row in rows) if dated else 0
            empty = "Nenhuma tarefa com prazo no período." if dated else "Nenhuma tarefa em aberto."
            if undated:
                (details if details else summaries).append(f"{undated} tarefas em aberto sem prazo")
            rows = due
        if not details and more:
            empty = f"A consulta de {name} retornou dados parciais."
        summaries.append(f"{name.capitalize()}: {'; '.join(details)}." if details else empty)
        if len(rows) > 3 or more:
            summaries.append(f"Há mais resultados em {name}.")
    return " ".join(summaries)


def task_day(value):
    if not isinstance(value, str):
        return date.min
    try:
        if "T" not in value:
            return date.fromisoformat(value)
        when = datetime.fromisoformat(value)
        if when.tzinfo:
            tz = os.getenv("EMILY_VOICE_TIMEZONE")
            when = when.astimezone(ZoneInfo(tz) if tz else None)
        return when.date()
    except ValueError:
        return date.min


def event_summary(row):
    start = row.get("start") or {}
    when = (start.get("dateTime") or start.get("date")) if isinstance(start, dict) else ""
    title = str(row.get("summary") or "Compromisso sem título")[:100]
    try:
        day, clock = when.split("T", 1) if when and "T" in when else (when, "")
        day = date.fromisoformat(day).strftime("%d/%m")
        return f"{day} às {clock[:5]}, {title}" if clock else f"{day}, {title}"
    except (TypeError, ValueError):
        return title
