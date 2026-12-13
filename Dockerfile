# Stage 1: Build the Go app
FROM golang:1.26-bookworm AS builder

# Set working directory inside container
WORKDIR /usr/src/app

# Install git if needed for go modules
RUN apt-get update && apt-get install -y git

# Copy go modules and download dependencies
COPY go.mod go.sum ./
RUN go mod download && go mod verify

# Copy the entire project
COPY . .

# Build the Go app (point to your main.go)
RUN go build -v -o /run-app ./cmd/myapp

# Stage 2: Minimal final image
FROM debian:bookworm

# Root certificates, so the app can make HTTPS/TLS connections (email via
# SMTP STARTTLS, Stripe). Without them every TLS connection fails with
# "x509: certificate signed by unknown authority".
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tesseract-ocr tesseract-ocr-eng \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

# Copy the compiled Go binary
COPY --from=builder /run-app .

# Copy static files and templates
COPY ./api/static ./api/static
COPY ./api/templates ./api/templates

# Expose port
EXPOSE 8080

# Start the app
CMD ["/app/run-app"]
