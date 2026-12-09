package repo

import (
	"database/sql"
	"os"
)

type Repos struct {
	Patient  *PatientRepo
	Doctor   *DoctorRepo
	Planning *PlanningRepo
	Motconsu *MotconsuRepo
	Health   *HealthRepo
	Catalog  *CatalogRepo
	Me       *MeRepo
}

func New(db *sql.DB) Repos {
	return Repos{
		Patient:  &PatientRepo{db: db},
		Doctor:   &DoctorRepo{db: db},
		Planning: &PlanningRepo{},
		Motconsu: &MotconsuRepo{db: db},
		Health:   &HealthRepo{db: db},
		Catalog:  &CatalogRepo{db: db},
		Me: &MeRepo{
			db:        db,
			diskRoots: ParseVirtualDiskRoots(os.Getenv("LK_VIRTUAL_DISK_ROOTS")),
		},
	}
}
