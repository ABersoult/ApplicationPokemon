FROM golang:1.27                                   
COPY quelpoke/quelpoke/ .
CMD ["go", "run", "main.go"]