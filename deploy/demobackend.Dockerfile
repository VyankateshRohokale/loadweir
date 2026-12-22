# The program is one static file, so the image needs nothing else.
FROM scratch
COPY demobackend /demobackend
USER 65534:65534
ENTRYPOINT ["/demobackend"]
