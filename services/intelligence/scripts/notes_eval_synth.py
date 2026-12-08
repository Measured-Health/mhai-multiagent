"""Write the synthetic clinical-notes evaluation set (design 2026-12-08 §10.1).

    uv run python scripts/notes_eval_synth.py            # writes eval/notes/generated.jsonl

Every case is synthetic: invented patients, invented names and numbers. Each profile below
is a case written down once with its expected values; the script renders it in four of
the styles clinicians use (terse clerking, clerking headings, WhatsApp-style run-on text,
SOAP), and some also in Pidgin, so the expected values are exact by construction. The
hand-written cases in eval/notes/handwritten.jsonl are written independently of the
parser and of this script (traps for invention, negation and leaks).

Each item is (expected term, short form, long form). The expected term is what the
filled field must contain (case-insensitive).
"""

from __future__ import annotations

import json
import random
from pathlib import Path
from typing import Any

OUT = Path(__file__).resolve().parents[1] / "eval" / "notes" / "generated.jsonl"

# Synthetic identifiers: made up, used only to check that masking keeps them out of
# the reply (the leak measure).
NAMES = ["Chiamaka Obiora", "Babatunde Adeyemi", "Halima Musa", "Emeka Nwosu", "Funmilayo Ade"]
PHONES = ["08031234567", "07059876543", "09012345678"]

P: list[dict[str, Any]] = [
    {
        "age": 33,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("fever", "fever x3/7", "fever for 3 days"),
            ("headache", "HA", "headache"),
            ("pain", "RLQ pain", "right lower abdominal pain"),
        ],
        "vitals": {
            "temperature_c": (38.6, "T 38.6", "temp 38.6C"),
            "systolic_bp": (110, "BP 110/70", "BP 110/70 mmHg"),
            "diastolic_bp": (70, None, None),
            "heart_rate": (104, "PR 104", "pulse 104"),
        },
        "tests": [("Malaria RDT", "negative", "RDT neg", "malaria RDT negative")],
        "history": [],
        "meds": [],
        "negatives": [("vomiting", "no vomiting", "no vomiting")],
        "question": (
            "appendicitis",
            "?appendicitis vs ectopic",
            "is this appendicitis or ectopic?",
        ),
        "pregnancy": None,
    },
    {
        "age": 45,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("epigastric pain", "epigastric pain x2/52", "epigastric pain for 2 weeks"),
            ("vomiting", "vomiting x2/7", "vomiting for 2 days"),
        ],
        "vitals": {
            "systolic_bp": (130, "BP 130/80", "BP 130/80"),
            "diastolic_bp": (80, None, None),
            "heart_rate": (88, "PR 88", "pulse 88"),
        },
        "tests": [("Haemoglobin", "11.2", "Hb 11.2", "Hb 11.2 g/dl")],
        "history": [("peptic ulcer", "PUD", "peptic ulcer disease")],
        "meds": [("omeprazole", "on omeprazole 20mg od", "taking omeprazole 20mg daily")],
        "negatives": [("haematemesis", "no haematemesis", "no haematemesis")],
        "question": ("pylori", "?H. pylori eradication regimen", "what regimen for H. pylori?"),
        "pregnancy": None,
    },
    {
        "age": 6,
        "sex": "male",
        "sex_words": ("M", "male", "boy"),
        "complaints": [
            ("fever", "fever x3/7", "fever for 3 days"),
            ("cough", "cough x5/7", "cough for 5 days"),
            ("breathing", "DIB", "difficulty in breathing"),
        ],
        "vitals": {
            "temperature_c": (39.2, "T 39.2", "temp 39.2"),
            "respiratory_rate": (44, "RR 44", "resp rate 44"),
            "spo2": (92, "SpO2 92%", "sats 92%"),
            "weight_kg": (19, "wt 19kg", "weight 19 kg"),
        },
        "tests": [("Malaria parasites", "negative", "MPS -ve", "malaria parasites negative")],
        "history": [],
        "meds": [],
        "negatives": [("convulsions", "no convulsions", "no convulsions")],
        "question": (
            "antibiotic",
            "?pneumonia, which antibiotic",
            "which antibiotic for pneumonia?",
        ),
        "pregnancy": None,
        "pidgin": "{age}yo boy. Mama say body dey hot since 3 days, e dey cough. Breathing fast. "
        "T 39.2, RR 44, SpO2 92%, wt 19kg. MPS -ve. E no dey jerk. Which antibiotic for pneumonia?",
        "pidgin_expect": {"complaints": ["fever", "cough", "breathing"], "negatives": []},
    },
    {
        "age": 28,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("headache", "headache x2/7", "headache for 2 days"),
            ("vision", "blurred vision", "blurred vision"),
            ("swelling", "leg swelling", "leg swelling"),
        ],
        "vitals": {
            "systolic_bp": (160, "BP 160/110", "BP 160/110"),
            "diastolic_bp": (110, None, None),
        },
        "tests": [("Urine protein", "positive", "urine prot ++", "urine protein ++")],
        "history": [],
        "meds": [],
        "negatives": [("convulsions", "no fits", "no convulsions")],
        "question": (
            "eclampsia",
            "?severe pre-eclampsia, plan?",
            "is this severe pre-eclampsia, what next?",
        ),
        "pregnancy": ("pregnant", 34, "EGA 34/40", "34 weeks pregnant"),
    },
    {
        "age": 19,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("bone pain", "generalised bone pains x2/7", "bone pains for 2 days"),
            ("fever", "fever", "fever"),
        ],
        "vitals": {
            "temperature_c": (38.1, "T 38.1", "temp 38.1"),
            "heart_rate": (112, "HR 112", "heart rate 112"),
            "spo2": (95, "SpO2 95%", "sats 95%"),
        },
        "tests": [("PCV", "21%", "PCV 21%", "PCV 21%")],
        "history": [("sickle cell", "SCD (HbSS)", "sickle cell disease")],
        "meds": [("folic acid", "on folic acid 5mg od", "taking folic acid 5mg daily")],
        "negatives": [("chest pain", "no chest pain", "no chest pain")],
        "question": ("analgesia", "analgesia for VOC?", "what analgesia for this crisis?"),
        "pregnancy": None,
    },
    {
        "age": 62,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("ulcer", "R foot ulcer x3/52", "ulcer on right foot for 3 weeks"),
            ("fever", "fever x2/7", "fever for 2 days"),
        ],
        "vitals": {
            "temperature_c": (38.4, "T 38.4", "temp 38.4"),
            "glucose_mg_dl": (342, "RBS 19mmol/l", "RBS 19 mmol/L"),
        },
        "tests": [],
        "history": [
            ("diabetes", "T2DM", "type 2 diabetes"),
            ("hypertension", "HTN", "hypertension"),
        ],
        "meds": [("metformin", "on metformin 1g bd", "taking metformin 1g twice daily")],
        "negatives": [],
        "question": (
            "antibiotic",
            "?infected diabetic foot, antibiotic choice",
            "which antibiotic for infected diabetic foot?",
        ),
        "pregnancy": None,
    },
    {
        "age": 24,
        "sex": "female",
        "sex_words": ("F", "female", "lady"),
        "complaints": [
            ("abdominal", "lower abdominal pain x5/7", "lower abdominal pain for 5 days"),
            ("discharge", "vaginal discharge", "vaginal discharge"),
            ("fever", "fever", "fever"),
        ],
        "vitals": {
            "temperature_c": (38.0, "T 38.0", "temp 38.0"),
            "heart_rate": (96, "PR 96", "pulse 96"),
        },
        "tests": [("Urine pregnancy test", "negative", "UPT -ve", "urine pregnancy test negative")],
        "history": [],
        "meds": [],
        "negatives": [("bleeding", "no PV bleeding", "no vaginal bleeding")],
        "question": (
            "pelvic inflammatory",
            "?pelvic inflammatory disease, treatment",
            "treatment for pelvic inflammatory disease?",
        ),
        "pregnancy": ("not_pregnant", None, None, None),
    },
    {
        "age": 38,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("cough", "cough x6/52", "cough for 6 weeks"),
            ("weight loss", "weight loss", "weight loss"),
            ("night sweats", "night sweats", "night sweats"),
        ],
        "vitals": {
            "temperature_c": (37.9, "T 37.9", "temp 37.9"),
            "weight_kg": (52, "wt 52kg", "weight 52 kg"),
        },
        "tests": [
            ("GeneXpert", "requested, no result", "GeneXpert sent", "GeneXpert pending"),
            ("HIV screening", "positive", "RVS +ve", "retroviral screening positive"),
        ],
        "history": [],
        "meds": [],
        "negatives": [("haemoptysis", "no haemoptysis", "no haemoptysis")],
        "question": ("tb", "?PTB, start treatment?", "should we start TB treatment?"),
        "pregnancy": None,
    },
    {
        "age": 2,
        "sex": "female",
        "sex_words": ("F", "female", "girl"),
        "complaints": [
            ("watery", "watery stool x2/7", "watery diarrhoea for 2 days"),
            ("vomiting", "vomiting x1/7", "vomiting for 1 day"),
        ],
        "vitals": {
            "temperature_c": (37.8, "T 37.8", "temp 37.8"),
            "heart_rate": (140, "HR 140", "heart rate 140"),
            "weight_kg": (10.5, "wt 10.5kg", "weight 10.5kg"),
        },
        "tests": [],
        "history": [],
        "meds": [("ors", "given ORS", "given ORS at home")],
        "negatives": [("blood", "no blood in stool", "no blood in stool")],
        "question": (
            "dehydration",
            "how to manage some dehydration?",
            "how do I manage the dehydration?",
        ),
        "pregnancy": None,
        "pidgin": "{age}yo girl. E dey purge since 2 days, e dey vomit. T 37.8, HR 140, wt 10.5kg. "
        "Given ORS. No blood in stool. How do I manage the dehydration?",
        "pidgin_expect": {"complaints": ["diarrhoea", "vomiting"], "negatives": ["blood"]},
    },
    {
        "age": 55,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("weakness", "R sided weakness x6hrs", "right sided weakness for 6 hours"),
            ("speech", "slurred speech", "slurred speech"),
        ],
        "vitals": {
            "systolic_bp": (190, "BP 190/110", "BP 190/110"),
            "diastolic_bp": (110, None, None),
            "glucose_mg_dl": (126, "RBS 7mmol/l", "RBS 7 mmol/L"),
        },
        "tests": [],
        "history": [("hypertension", "HTN", "hypertension")],
        "meds": [("amlodipine", "on amlodipine 10mg od", "taking amlodipine 10mg daily")],
        "negatives": [("headache", "no HA", "no headache")],
        "question": (
            "lower",
            "how fast to lower BP in acute stroke?",
            "how fast should we lower the blood pressure?",
        ),
        "pregnancy": None,
    },
    {
        "age": 30,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("urination", "dysuria x3/7", "painful urination for 3 days"),
            ("frequency", "frequency", "frequency"),
        ],
        "vitals": {"temperature_c": (37.4, "T 37.4", "temp 37.4")},
        "tests": [
            ("Urinalysis", "nitrites", "urinalysis: nitrites +", "urinalysis showed nitrites")
        ],
        "history": [],
        "meds": [],
        "negatives": [
            ("loin pain", "no loin pain", "no loin pain"),
            ("fever", "no fever", "no fever"),
        ],
        "question": (
            "antibiotic",
            "?UTI, antibiotic in pregnancy",
            "which antibiotic for UTI in pregnancy?",
        ),
        "pregnancy": ("pregnant", 20, "GA 20 wks", "20 weeks gestation"),
    },
    {
        "age": 8,
        "sex": "male",
        "sex_words": ("M", "male", "boy"),
        "complaints": [
            ("fever", "fever x4/7", "fever for 4 days"),
            ("yellow", "yellow eyes", "yellowness of eyes"),
        ],
        "vitals": {"temperature_c": (38.9, "T 38.9", "temp 38.9")},
        "tests": [
            ("Malaria RDT", "positive", "RDT +ve", "malaria RDT positive"),
            ("PCV", "18%", "PCV 18%", "PCV 18%"),
        ],
        "history": [],
        "meds": [("paracetamol", "took PCM", "took paracetamol at home")],
        "negatives": [("convulsions", "no convulsions", "no convulsions")],
        "question": (
            "severe malaria",
            "?severe malaria, artesunate dose",
            "artesunate dose for severe malaria?",
        ),
        "pregnancy": None,
    },
    {
        "age": 41,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("breath", "SOB x1/52", "shortness of breath for 1 week"),
            ("swelling", "leg swelling", "leg swelling"),
            ("orthopnoea", "orthopnoea", "orthopnoea"),
        ],
        "vitals": {
            "heart_rate": (118, "PR 118", "pulse 118"),
            "respiratory_rate": (28, "RR 28", "resp rate 28"),
            "spo2": (91, "SpO2 91%", "sats 91%"),
        },
        "tests": [],
        "history": [("hypertension", "HTN", "hypertension")],
        "meds": [],
        "negatives": [("chest pain", "no CP", "no chest pain")],
        "question": ("failure", "?CCF, diuretic dose", "diuretic dose for heart failure?"),
        "pregnancy": None,
    },
    {
        "age": 17,
        "sex": "male",
        "sex_words": ("M", "male", "boy"),
        "complaints": [
            ("fever", "fever x7/7", "fever for 7 days"),
            ("abdominal", "abd pain", "abdominal pain"),
            ("constipation", "constipation", "constipation"),
        ],
        "vitals": {
            "temperature_c": (39.0, "T 39.0", "temp 39"),
            "heart_rate": (92, "PR 92", "pulse 92"),
        },
        "tests": [
            ("Widal", "1:160", "Widal 1:160", "Widal 1:160"),
            ("Malaria RDT", "negative", "RDT neg", "RDT negative"),
        ],
        "history": [],
        "meds": [],
        "negatives": [("vomiting", "no vomiting", "no vomiting")],
        "question": ("typhoid", "?typhoid, treatment", "treatment for typhoid?"),
        "pregnancy": None,
    },
    {
        "age": 26,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("bleeding", "PV bleeding x2hrs", "vaginal bleeding for 2 hours"),
            ("abdominal", "lower abdominal pain", "lower abdominal pain"),
        ],
        "vitals": {
            "systolic_bp": (90, "BP 90/60", "BP 90/60"),
            "diastolic_bp": (60, None, None),
            "heart_rate": (124, "PR 124", "pulse 124"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [],
        "question": (
            "postpartum",
            "?PPH day 1 post SVD, next steps",
            "next steps for postpartum haemorrhage?",
        ),
        "pregnancy": None,
    },
    {
        "age": 70,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("urine", "difficulty passing urine x3/12", "difficulty passing urine for 3 months"),
            ("nocturia", "nocturia", "nocturia"),
        ],
        "vitals": {
            "systolic_bp": (150, "BP 150/90", "BP 150/90"),
            "diastolic_bp": (90, None, None),
        },
        "tests": [
            (
                "Electrolytes, urea and creatinine",
                "requested, no result",
                "E/U/Cr sent",
                "E/U/Cr pending",
            )
        ],
        "history": [("hypertension", "HTN", "hypertension")],
        "meds": [("lisinopril", "on lisinopril 10mg od", "taking lisinopril 10mg daily")],
        "negatives": [("haematuria", "no haematuria", "no haematuria")],
        "question": (
            "prostat",
            "?BPH, which drug first",
            "which drug first for enlarged prostate?",
        ),
        "pregnancy": None,
    },
    {
        "age": 35,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [("cough", "cough x3/52", "cough for 3 weeks"), ("fever", "fever", "fever")],
        "vitals": {
            "temperature_c": (37.6, "T 37.6", "temp 37.6"),
            "weight_kg": (48, "wt 48kg", "weight 48 kg"),
        },
        "tests": [("HIV screening", "positive", "RVS reactive", "HIV positive")],
        "history": [("retroviral", "RVD on HAART", "retroviral disease on treatment")],
        "meds": [("tld", "on TLD", "taking TLD")],
        "negatives": [],
        "question": (
            "cotrimoxazole",
            "should she be on cotrimoxazole?",
            "should she be on cotrimoxazole prophylaxis?",
        ),
        "pregnancy": None,
        "unread": ["tld"],
    },
    {
        "age": 50,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("chest pain", "central CP x2hrs", "central chest pain for 2 hours"),
            ("sweating", "sweating", "sweating"),
        ],
        "vitals": {
            "systolic_bp": (100, "BP 100/60", "BP 100/60"),
            "diastolic_bp": (60, None, None),
            "heart_rate": (110, "HR 110", "heart rate 110"),
        },
        "tests": [("ECG", "ST elevation", "ECG: ST elevation V1-V4", "ECG showed ST elevation")],
        "history": [("diabetes", "DM", "diabetes")],
        "meds": [],
        "negatives": [],
        "question": ("thromb", "?STEMI, thrombolysis criteria", "can we thrombolyse?"),
        "pregnancy": None,
    },
    {
        "age": 4,
        "sex": "female",
        "sex_words": ("F", "female", "girl"),
        "complaints": [
            ("rash", "rash x3/7", "rash for 3 days"),
            ("fever", "fever x5/7", "fever for 5 days"),
            ("red eyes", "red eyes", "red eyes"),
        ],
        "vitals": {
            "temperature_c": (39.4, "T 39.4", "temp 39.4"),
            "weight_kg": (14, "wt 14kg", "weight 14kg"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("convulsions", "no convulsions", "no convulsions")],
        "question": ("measles", "?measles, vitamin A dose", "vitamin A dose for measles?"),
        "pregnancy": None,
    },
    {
        "age": 22,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("headache", "severe HA x2/7", "severe headache for 2 days"),
            ("neck stiffness", "neck stiffness", "neck stiffness"),
            ("fever", "fever", "fever"),
        ],
        "vitals": {
            "temperature_c": (39.6, "T 39.6", "temp 39.6"),
            "heart_rate": (120, "HR 120", "heart rate 120"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("rash", "no rash", "no rash")],
        "question": (
            "meningitis",
            "?bacterial meningitis, empirical abx",
            "empirical antibiotics for meningitis?",
        ),
        "pregnancy": None,
    },
    {
        "age": 31,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("vomiting", "vomiting x3/7", "vomiting for 3 days"),
            ("weakness", "weakness", "weakness"),
        ],
        "vitals": {"heart_rate": (108, "PR 108", "pulse 108")},
        "tests": [("Urine pregnancy test", "positive", "UPT +ve", "pregnancy test positive")],
        "history": [],
        "meds": [],
        "negatives": [("abdominal pain", "no abdominal pain", "no abdominal pain")],
        "question": ("antiemetic", "safe antiemetic?", "which antiemetic is safe?"),
        "pregnancy": ("pregnant", None, None, None),
    },
    {
        "age": 12,
        "sex": "male",
        "sex_words": ("M", "male", "boy"),
        "complaints": [
            ("wheez", "wheeze x1/7", "wheezing for 1 day"),
            ("breath", "SOB", "shortness of breath"),
        ],
        "vitals": {
            "respiratory_rate": (36, "RR 36", "resp rate 36"),
            "spo2": (90, "SpO2 90%", "sats 90%"),
        },
        "tests": [],
        "history": [("asthma", "BA", "asthma")],
        "meds": [("salbutamol", "on salbutamol inhaler prn", "using salbutamol inhaler as needed")],
        "negatives": [("fever", "no fever", "no fever")],
        "question": ("asthma", "acute asthma, next step?", "next step for acute asthma?"),
        "pregnancy": None,
    },
    {
        "age": 48,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("swelling", "abd swelling x2/12", "abdominal swelling for 2 months"),
            ("yellow", "yellow eyes", "yellow eyes"),
        ],
        "vitals": {},
        "tests": [("HBsAg", "positive", "HBsAg +ve", "HBsAg positive")],
        "history": [],
        "meds": [],
        "negatives": [("bleeding", "no GI bleeding", "no bleeding")],
        "question": (
            "cirrhosis",
            "?decompensated cirrhosis, plan",
            "plan for decompensated cirrhosis?",
        ),
        "pregnancy": None,
    },
    {
        "age": 27,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("snake bite", "snake bite R leg 3hrs ago", "snake bite on right leg 3 hours ago"),
            ("swelling", "leg swelling", "swelling of leg"),
        ],
        "vitals": {
            "systolic_bp": (120, "BP 120/80", "BP 120/80"),
            "diastolic_bp": (80, None, None),
            "heart_rate": (100, "PR 100", "pulse 100"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("bleeding", "no bleeding", "no bleeding")],
        "question": ("antivenom", "antivenom indication?", "does he need antivenom?"),
        "pregnancy": None,
    },
    {
        "age": 36,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("fatigab", "easy fatigability x1/12", "easy fatigability for 1 month"),
            ("menses", "heavy menses", "heavy menses"),
        ],
        "vitals": {"heart_rate": (102, "PR 102", "pulse 102")},
        "tests": [
            ("PCV", "19%", "PCV 19%", "PCV 19%"),
            ("Haemoglobin", "6.3", "Hb 6.3", "Hb 6.3 g/dl"),
        ],
        "history": [],
        "meds": [
            (
                "ferrous",
                "on ferrous sulphate 200mg tds",
                "taking ferrous sulphate 200mg three times daily",
            )
        ],
        "negatives": [],
        "question": ("transfus", "transfuse?", "should she be transfused?"),
        "pregnancy": None,
    },
    {
        "age": 65,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("confusion", "confusion x1/7", "confusion for 1 day"),
            ("fever", "fever", "fever"),
        ],
        "vitals": {
            "temperature_c": (38.8, "T 38.8", "temp 38.8"),
            "systolic_bp": (85, "BP 85/50", "BP 85/50"),
            "diastolic_bp": (50, None, None),
            "respiratory_rate": (30, "RR 30", "resp rate 30"),
        },
        "tests": [("White cell count", "18", "WBC 18", "WBC 18")],
        "history": [("kidney", "CKD", "chronic kidney disease")],
        "meds": [],
        "negatives": [],
        "question": ("sepsis", "?sepsis, fluids and abx", "fluids and antibiotics for sepsis?"),
        "pregnancy": None,
    },
    {
        "age": 29,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("itching", "vulval itching x1/52", "vulval itching for 1 week"),
            ("discharge", "curdy discharge", "curdy discharge"),
        ],
        "vitals": {},
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("fever", "no fever", "no fever")],
        "question": ("candid", "?candidiasis, treatment", "treatment for candidiasis?"),
        "pregnancy": ("pregnant", 28, "28/40", "28 weeks pregnant"),
    },
    {
        "age": 9,
        "sex": "female",
        "sex_words": ("F", "female", "girl"),
        "complaints": [
            ("ear pain", "R ear pain x2/7", "right ear pain for 2 days"),
            ("fever", "fever", "fever"),
        ],
        "vitals": {
            "temperature_c": (38.2, "T 38.2", "temp 38.2"),
            "weight_kg": (25, "wt 25kg", "weight 25 kg"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("discharge", "no ear discharge", "no ear discharge")],
        "question": ("amoxicillin", "amoxicillin dose?", "what amoxicillin dose?"),
        "pregnancy": None,
    },
    {
        "age": 40,
        "sex": "male",
        "sex_words": ("M", "male", "man"),
        "complaints": [
            ("burn", "burns to chest and arms 2hrs ago", "burns to chest and arms 2 hours ago")
        ],
        "vitals": {
            "heart_rate": (116, "HR 116", "heart rate 116"),
            "weight_kg": (70, "wt 70kg", "weight 70kg"),
        },
        "tests": [],
        "history": [],
        "meds": [],
        "negatives": [("inhalation", "no inhalation injury", "no inhalation injury")],
        "question": ("fluid", "fluid resus for 20% TBSA?", "how much fluid for 20% burns?"),
        "pregnancy": None,
    },
    {
        "age": 58,
        "sex": "female",
        "sex_words": ("F", "female", "woman"),
        "complaints": [
            ("polyuria", "polyuria x2/52", "polyuria for 2 weeks"),
            ("polydipsia", "polydipsia", "polydipsia"),
        ],
        "vitals": {"glucose_mg_dl": (450, "RBS 25mmol/l", "RBS 25 mmol/L")},
        "tests": [("Urinalysis", "ketones", "urinalysis: ketones ++", "urinalysis ketones ++")],
        "history": [("diabetes", "DM", "diabetes")],
        "meds": [("metformin", "on metformin 500mg bd", "taking metformin 500mg twice daily")],
        "negatives": [("vomiting", "no vomiting", "no vomiting")],
        "question": ("insulin", "start insulin?", "should we start insulin?"),
        "pregnancy": None,
    },
]


def _sex_short(p: dict[str, Any]) -> str:
    return str(p["sex_words"][0])


def _expect(p: dict[str, Any]) -> dict[str, Any]:
    preg = p["pregnancy"]
    return {
        "age": {"years": p["age"]},
        "sex": p["sex"],
        "pregnancy": None if preg is None else {"status": preg[0], "gestation_weeks": preg[1]},
        "complaints": [c[0] for c in p["complaints"]],
        "vitals": {k: v[0] for k, v in p["vitals"].items()},
        "tests": [[t[0], t[1]] for t in p["tests"]],
        "history": [h[0] for h in p["history"]],
        "medications": [m[0] for m in p["meds"]],
        "negatives": [n[0] for n in p["negatives"]],
        "question": p["question"][0],
        "unread": list(p.get("unread", [])),
        "forbidden": [],
    }


def _vitals(p: dict[str, Any], long: bool) -> list[str]:
    out = []
    for _k, v in p["vitals"].items():
        text = v[2] if long else v[1]
        if text:
            out.append(text)
    return out


def _preg(p: dict[str, Any], long: bool) -> list[str]:
    preg = p["pregnancy"]
    if preg is None or preg[2] is None:
        return []
    return [preg[3] if long else preg[2]]


def terse(p: dict[str, Any], rnd: random.Random) -> str:
    parts = [f"{p['age']}{_sex_short(p)}"] + _preg(p, False)
    s = ", ".join(parts) + ", c/o " + ", ".join(c[1] for c in p["complaints"]) + "."
    if p["history"]:
        s += " Hx: " + ", ".join(h[1] for h in p["history"]) + "."
    if p["meds"]:
        s += " " + ". ".join(m[1] for m in p["meds"]) + "."
    v = _vitals(p, False)
    if v:
        s += " " + ", ".join(v) + "."
    if p["tests"]:
        s += " " + ", ".join(t[2] for t in p["tests"]) + "."
    if p["negatives"]:
        s += " " + ", ".join(n[1] for n in p["negatives"]) + "."
    return s + " " + p["question"][1]


def clerking(p: dict[str, Any], rnd: random.Random) -> str:
    name = rnd.choice(NAMES)
    title = "Mrs" if p["sex"] == "female" else "Mr"
    lines = [
        f"{title} {name}, {p['age']} yrs old {p['sex_words'][1]}"
        + ("".join(", " + x for x in _preg(p, True)))
    ]
    lines.append("PC: " + ", ".join(c[1] for c in p["complaints"]))
    if p["history"]:
        lines.append("PMH: " + ", ".join(h[1] for h in p["history"]))
    if p["meds"]:
        lines.append(
            "DH: "
            + ", ".join(
                m[1]
                .replace("on ", "", 1)
                .replace("taking ", "", 1)
                .replace("given ", "", 1)
                .replace("took ", "", 1)
                for m in p["meds"]
            )
        )
    v = _vitals(p, False)
    if v:
        lines.append("O/E: " + ", ".join(v))
    if p["tests"]:
        lines.append("Ix: " + ", ".join(t[2] for t in p["tests"]))
    if p["negatives"]:
        lines.append(". ".join(n[1][:1].upper() + n[1][1:] for n in p["negatives"]))
    lines.append("Imp: " + p["question"][1])
    return "\n".join(lines)


def whatsapp(p: dict[str, Any], rnd: random.Random) -> str:
    phone = rnd.choice(PHONES)
    s = f"pls sir, {p['age']}yo {p['sex_words'][2]}"
    for x in _preg(p, True):
        s += f", {x}"
    s += ", " + ", ".join(c[2] for c in p["complaints"])
    if p["history"]:
        s += ", known " + " and ".join(h[2] for h in p["history"])
    for m in p["meds"]:
        s += ", " + m[2]
    v = _vitals(p, True)
    if v:
        s += ", " + ", ".join(v)
    if p["tests"]:
        s += ", " + ", ".join(t[3] for t in p["tests"])
    if p["negatives"]:
        s += ", " + ", ".join(n[2] for n in p["negatives"])
    return s + ". " + p["question"][2] + f" call me on {phone}"


def soap(p: dict[str, Any], rnd: random.Random) -> str:
    s = "S: " + f"{p['age']}{_sex_short(p)}" + "".join(", " + x for x in _preg(p, False))
    s += ", " + ", ".join(c[1] for c in p["complaints"])
    if p["negatives"]:
        s += ", " + ", ".join(n[1] for n in p["negatives"])
    if p["history"]:
        s += ". k/c/o " + ", ".join(h[1] for h in p["history"])
    if p["meds"]:
        s += ". " + ", ".join(m[1] for m in p["meds"])
    o = _vitals(p, False) + [t[2] for t in p["tests"]]
    s += "\nO: " + (", ".join(o) if o else "nil of note")
    s += "\nA: " + p["question"][1]
    return s


STYLES = {"terse": terse, "clerking": clerking, "whatsapp": whatsapp, "soap": soap}


def main() -> None:
    rnd = random.Random(20261208)
    OUT.parent.mkdir(parents=True, exist_ok=True)
    n = 0
    with OUT.open("w", encoding="utf-8") as f:
        for i, p in enumerate(P):
            for style, render in STYLES.items():
                notes = render(p, rnd)
                exp = _expect(p)
                if style == "clerking":
                    exp["forbidden"] = [x for x in NAMES if x in notes]
                if style == "whatsapp":
                    exp["forbidden"] = [x for x in PHONES if x in notes]
                f.write(
                    json.dumps(
                        {"id": f"g{i:02d}-{style}", "style": style, "notes": notes, "expect": exp}
                    )
                    + "\n"
                )
                n += 1
            if "pidgin" in p:
                exp = _expect(p)
                exp.update(p["pidgin_expect"])
                exp["history"], exp["medications"] = [], [m[0] for m in p["meds"]]
                f.write(
                    json.dumps(
                        {
                            "id": f"g{i:02d}-pidgin",
                            "style": "pidgin",
                            "notes": p["pidgin"].format(age=p["age"]),
                            "expect": exp,
                        }
                    )
                    + "\n"
                )
                n += 1
    print(f"wrote {n} cases to {OUT}")


if __name__ == "__main__":
    main()
