FROM python:3.12-slim
WORKDIR /app
COPY requirements.txt fetch.py ./
RUN pip install --no-cache-dir -r requirements.txt && python fetch.py
COPY app.py .
USER nobody
EXPOSE 8082
CMD ["python", "app.py"]
