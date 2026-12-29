# EstadoWebs

Panel ligero para comprobar la disponibilidad de webs. Permite añadir y eliminar
sitios, ver su estado HTTP, tiempo de respuesta e historial reciente.

## Ejecutar

Necesitas Go 1.22 o posterior:

```sh
go run .
```

Abre [http://localhost:8080](http://localhost:8080). El servidor comprueba los
sitios cada 30 segundos y guarda la lista y el historial en `data/sites.json`.
La ubicación se puede cambiar con `SITES_DATA_PATH`.

Para compilar un ejecutable de Windows de 64 bits:

```sh
GOOS=windows GOARCH=amd64 go build -o estadowebs.exe .
```

Por defecto, el servidor solo escucha en `127.0.0.1:8080`. Para cambiar la
dirección de escucha, configura `ADDR`. No expongas el servidor directamente a
Internet sin añadir autenticación y controles de acceso.
