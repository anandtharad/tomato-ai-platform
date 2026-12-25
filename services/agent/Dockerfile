FROM python:3.12-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY *.py ./
COPY web web
USER nobody
EXPOSE 8000
CMD ["sh", "-c", "exec uvicorn app:app --host '' --port ${PORT:-8000} --no-access-log"]
