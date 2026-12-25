FROM python:3.12-slim AS model
WORKDIR /build
RUN pip install --no-cache-dir numpy==2.2.6 onnx==1.18.0
COPY fetch.py narrow.py ./
RUN python fetch.py && python narrow.py model/model_int8.onnx model/narrow.onnx && mv model/narrow.onnx model/model_int8.onnx

FROM python:3.12-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY --from=model /build/model model
COPY app.py .
USER nobody
EXPOSE 8082
CMD ["python", "app.py"]
