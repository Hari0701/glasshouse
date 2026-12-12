# Optional per docs/architecture.md: "If it is down, the Go planner falls
# back to static statistics." Stdlib-only service — no requirements.txt,
# nothing to pip install, so the base image alone is enough.
FROM python:3.12-slim
WORKDIR /app
COPY . .
EXPOSE 8090
CMD ["python3", "service.py", "8090"]
