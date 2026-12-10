# Use the official Go 1.25 image as the build stage
FROM golang:1.25-bookworm AS builder

# Set the working directory inside the container
WORKDIR /app

# Copy the dependency declarations and checksums
COPY go.mod go.sum ./

# Download Go dependencies before copying the source code
RUN go mod download

# Copy all Go source files into the working directory
COPY *.go ./

# Compile the application without C dependencies
# Prevent modifications to go.mod and output the executable to /makeline
RUN CGO_ENABLED=0 go build -mod=readonly -o /makeline .

# Use a lightweight Debian image for the runtime stage
FROM debian:bookworm-slim

# Install CA certificates to support secure connections to Azure services
# Remove cached package lists to reduce image size
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*

# Copy the compiled executable from the build stage
COPY --from=builder /makeline /usr/local/bin/makeline

# Document the port used by the Makeline service
EXPOSE 3001

# Start the Makeline service when the container launches
CMD ["makeline"]